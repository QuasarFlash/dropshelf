package api

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const exampleAnchor = `{"path":"/","selector":"#chart > div:nth-of-type(3)","tag":"div","text":"Mar","box":{"x":0.41,"y":212,"w":0.08,"h":96},"width":1280}`

// anchorWith is the example anchor with one field's raw JSON value replaced, or removed when value
// is empty.
func anchorWith(t *testing.T, field, value string) string {
	t.Helper()
	var m map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(exampleAnchor), &m))
	if value == "" {
		delete(m, field)
	} else {
		m[field] = json.RawMessage(value)
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	return string(b)
}

// TestAnchorShape walks the limits of design 2026-10-24 section 5.2, confirmed by the spike.
func TestAnchorShape(t *testing.T) {
	legacy, err := validateAnchor(json.RawMessage(exampleAnchor))
	require.NoError(t, err, "the spec's example")
	require.JSONEq(t, exampleAnchor, string(legacy), "one spot has no additional field")
	legacy, err = validateAnchor(json.RawMessage(anchorWith(t, "text", "")))
	require.NoError(t, err)
	require.JSONEq(t, anchorWith(t, "text", `""`), string(legacy), "one spot may omit its text")
	_, err = validateAnchor(json.RawMessage(anchorWith(t, "text", `""`)))
	require.NoError(t, err, "an empty text, as on an image")
	out, err := validateAnchor(json.RawMessage(anchorWith(t, "point", `{"x":0.25,"y":1}`)))
	require.NoError(t, err, "a point inside the element")
	require.Contains(t, string(out), `"point":{"x":0.25,"y":1}`, "the point is kept")

	// A pin placed without a viewer names the element and has no box and no width (design
	// 2026-11-20 part 2); the two come together or not at all, and none is made up for it.
	var named map[string]json.RawMessage
	require.NoError(t, json.Unmarshal([]byte(exampleAnchor), &named))
	delete(named, "box")
	delete(named, "width")
	bare, err := json.Marshal(named)
	require.NoError(t, err)
	out, err = validateAnchor(bare)
	require.NoError(t, err, "no box and no width")
	require.NotContains(t, string(out), "box")
	require.NotContains(t, string(out), "width")
	_, err = validateAnchor(json.RawMessage(anchorWith(t, "box", "")))
	require.Error(t, err, "a width without a box")
	_, err = validateAnchor(json.RawMessage(anchorWith(t, "width", "")))
	require.Error(t, err, "a box without a width")

	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	for name, raw := range map[string]string{
		"path over 1024 bytes":      anchorWith(t, "path", q("/"+strings.Repeat("p", 1024))),
		"path not from the root":    anchorWith(t, "path", q("about")),
		"selector over 512 bytes":   anchorWith(t, "selector", q(strings.Repeat("a", 513))),
		"empty selector":            anchorWith(t, "selector", `""`),
		"text over 200 characters":  anchorWith(t, "text", q(strings.Repeat("é", 201))),
		"tag in capitals":           anchorWith(t, "tag", `"DIV"`),
		"tag with a space":          anchorWith(t, "tag", `"a b"`),
		"box.x over 1":              anchorWith(t, "box", `{"x":1.5,"y":212,"w":0.08,"h":96}`),
		"box.y under 0":             anchorWith(t, "box", `{"x":0.41,"y":-1,"w":0.08,"h":96}`),
		"box.h past ten million":    anchorWith(t, "box", `{"x":0.41,"y":212,"w":0.08,"h":10000001}`),
		"box missing a field":       anchorWith(t, "box", `{"x":0.41,"y":212,"w":0.08}`),
		"point.x over 1":            anchorWith(t, "point", `{"x":1.2,"y":0.5}`),
		"point.y under 0":           anchorWith(t, "point", `{"x":0.5,"y":-0.1}`),
		"point missing a field":     anchorWith(t, "point", `{"x":0.5}`),
		"an unknown point field":    anchorWith(t, "point", `{"x":0.5,"y":0.5,"z":0}`),
		"width 0":                   anchorWith(t, "width", `0`),
		"width 10001":               anchorWith(t, "width", `10001`),
		"width not whole":           anchorWith(t, "width", `1280.5`),
		"no width":                  anchorWith(t, "width", ""),
		"an unknown field":          anchorWith(t, "color", `"red"`),
		"an unknown box field":      anchorWith(t, "box", `{"x":0.41,"y":212,"w":0.08,"h":96,"z":1}`),
		"a control character":       anchorWith(t, "text", `"Ma\u0007r"`),
		"a newline in the selector": anchorWith(t, "selector", `"#a\nb"`),
		"NaN as a string":           anchorWith(t, "box", `{"x":"NaN","y":212,"w":0.08,"h":96}`),
		"not an object":             `[]`,
		"null":                      `null`,
	} {
		_, err := validateAnchor(json.RawMessage(raw))
		require.Error(t, err, name)
	}
}

func TestAnchorGroup(t *testing.T) {
	const named = `{"path":"/","selector":"#total","tag":"b","text":"Total"}`
	viewer := strings.Replace(exampleAnchor, "nth-of-type(3)", "nth-of-type(4)", 1)
	group := func(spots ...string) string {
		return anchorWith(t, "additional", "["+strings.Join(spots, ",")+"]")
	}
	for _, raw := range []string{group(named), group(named, viewer)} {
		out, err := validateAnchor(json.RawMessage(raw))
		require.NoError(t, err)
		require.JSONEq(t, raw, string(out))
	}

	var extra []string
	for i := 1; i <= 8; i++ {
		extra = append(extra, strings.Replace(named, "#total", fmt.Sprintf("#total%d", i), 1))
	}
	_, err := validateAnchor(json.RawMessage(group(extra[:7]...)))
	require.NoError(t, err, "eight spots including the first")
	for name, raw := range map[string]string{
		"nine spots":                group(extra...),
		"no extra spots":            group(),
		"null array":                anchorWith(t, "additional", "null"),
		"not an array":              anchorWith(t, "additional", named),
		"null spot":                 group("null"),
		"duplicate of first":        group(exampleAnchor),
		"duplicate of another spot": group(named, strings.Replace(named, "Total", "Changed", 1)),
		"different page":            group(named, strings.Replace(viewer, `"/"`, `"/about"`, 1)),
		"nested group":              group(strings.Replace(group(named), "nth-of-type(3)", "nth-of-type(4)", 1)),
		"unknown key":               group(strings.Replace(named, "{", `{"colour":"red",`, 1)),
		"missing text":              group(`{"path":"/","selector":"#title","tag":"p"}`),
		"null text":                 group(`{"path":"/","selector":"#title","tag":"p","text":null}`),
		"missing selector":          group(`{"path":"/","tag":"p","text":""}`),
		"invalid box":               group(strings.Replace(viewer, "0.41", "1.5", 1)),
		"width without box":         group(strings.Replace(named, "{", `{"width":1280,`, 1)),
		"invalid point":             group(strings.Replace(named, "{", `{"point":{"x":0,"y":2},`, 1)),
		"long text":                 group(strings.Replace(named, "Total", strings.Repeat("é", 201), 1)),
	} {
		_, err := validateAnchor(json.RawMessage(raw))
		require.ErrorIs(t, err, errAnchor, name)
	}
}

func TestAPinnedCommentGetsANumber(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "talk")
	post := func(body string) (int, map[string]any) {
		rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/talk/comments", user: "bob", body: body})
		return rr.Code, out
	}
	code, out := post(`{"body":"make March blue","anchor":` + exampleAnchor + `}`)
	require.Equal(t, 201, code, out)
	require.Equal(t, float64(1), out["number"])
	anchor, _ := out["anchor"].(map[string]any)
	require.Equal(t, "#chart > div:nth-of-type(3)", anchor["selector"])
	first := out["id"].(string)

	code, out = post(`{"body":"and April","anchor":` + exampleAnchor + `}`)
	require.Equal(t, 201, code, out)
	require.Equal(t, float64(2), out["number"])

	code, out = post(`{"body":"plain"}`)
	require.Equal(t, 201, code, out)
	require.Equal(t, float64(3), out["number"], "a comment without a pin is numbered in the same sequence")
	require.Nil(t, out["anchor"])

	code, out = post(`{"body":"a reply","parentId":"` + first + `","anchor":` + exampleAnchor + `}`)
	require.Equal(t, 400, code, "a reply cannot be pinned: %v", out)
	code, out = post(`{"body":"bad","anchor":` + anchorWith(t, "tag", `"DIV"`) + `}`)
	require.Equal(t, 400, code, "an invalid anchor: %v", out)

	code, out = post(`{"body":"explicitly none","anchor":null}`)
	require.Equal(t, 201, code, out)
	require.Nil(t, out["anchor"], "an explicit null anchor is a plain comment")

	rr, page := f.do(t, call{method: "GET", path: "/api/v1/drops/talk/comments", user: "bob"})
	require.Equal(t, 200, rr.Code)
	items := page["items"].([]any)
	listed := items[0].(map[string]any)
	require.Equal(t, float64(1), listed["number"], "listed with its number")
	require.Equal(t, anchor, listed["anchor"], "listed with the anchor it was posted with")
}

// TestThePostedAnchorReadsBackTheSame keeps the 201 and the list byte-identical, so a client that
// compares the two sees one anchor, not two spellings of it.
func TestThePostedAnchorReadsBackTheSame(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "talk")
	group := anchorWith(t, "additional", `[{"path":"/","selector":"#total","tag":"b","text":"Total","point":{"x":0,"y":0.5}}]`)
	rr, _ := f.do(t, call{method: "POST", path: "/api/v1/drops/talk/comments", user: "bob", body: `{"body":"x","anchor":` + group + `}`})
	requireAnswerMatches(t, contractDoc(t), "POST", "/api/v1/drops/{slug}/comments", 201, rr)
	var posted struct {
		Anchor json.RawMessage `json:"anchor"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &posted))
	require.JSONEq(t, group, string(posted.Anchor))
	rr, _ = f.do(t, call{method: "GET", path: "/api/v1/drops/talk/comments", user: "bob"})
	var page struct {
		Items []struct {
			Anchor json.RawMessage `json:"anchor"`
		} `json:"items"`
	}
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &page))
	require.Len(t, page.Items, 1, "one thread for both spots")
	require.Equal(t, string(page.Items[0].Anchor), string(posted.Anchor))
}

// TestAnEscapedAnchorFitsTheReader sends a body at the cap and an anchor at its limits with every
// character \u-escaped, the way Python's json.dumps sends non-ASCII: the reader is sized for the
// wire, so only the handler's own checks decide.
func TestAnEscapedAnchorFitsTheReader(t *testing.T) {
	f := newFixture(t)
	f.deployDrop(t, "alice", "talk")
	esc := func(s string) string {
		var b strings.Builder
		for _, r := range s {
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		return `"` + b.String() + `"`
	}
	var spots []string
	for i := range 8 {
		spots = append(spots, fmt.Sprintf(`{"path":%s,"selector":%s,"tag":"p","text":%s,"box":{"x":0,"y":0,"w":1,"h":1},"width":1280}`,
			esc("/"+strings.Repeat("p", 1023)), esc(fmt.Sprintf("#%0511d", i)), esc(strings.Repeat("t", 200))))
	}
	anchor := strings.TrimSuffix(spots[0], "}") + `,"additional":[` + strings.Join(spots[1:], ",") + `]}`
	body := `{"body":` + esc(strings.Repeat("a", f.deps.MaxCommentBytes)) + `,"anchor":` + anchor + `}`
	rr, out := f.do(t, call{method: "POST", path: "/api/v1/drops/talk/comments", user: "bob", body: body})
	require.Equal(t, 201, rr.Code, out)
	require.Equal(t, float64(1), out["number"])
}
