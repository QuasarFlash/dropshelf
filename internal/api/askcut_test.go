package api

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// sqlBody is a database answer of n rows, each holding one string of rowBytes bytes.
func sqlBody(n, rowBytes int) []byte {
	var b strings.Builder
	b.WriteString(`{"columns":[{"name":"i","type":"int"},{"name":"v","type":"string"}],"rows":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `[%d,%q]`, i, strings.Repeat("x", rowBytes))
	}
	b.WriteString(`]}`)
	return []byte(b.String())
}

func rowsOf(t *testing.T, out []byte) [][]any {
	t.Helper()
	var v struct {
		Columns []map[string]string `json:"columns"`
		Rows    [][]any             `json:"rows"`
	}
	require.NoError(t, json.Unmarshal(out, &v))
	require.Len(t, v.Columns, 2, "the columns are kept whole")
	require.NotNil(t, v.Rows, "rows is a list, never null")
	return v.Rows
}

func TestCutAnswerSQL(t *testing.T) {
	out, complete, left, err := cutAnswer(sqlBody(580, 4), true)
	require.NoError(t, err)
	require.True(t, json.Valid(out))
	rows := rowsOf(t, out)
	require.Len(t, rows, 200)
	require.EqualValues(t, 0, rows[0][0], "the leading rows, in their order")
	require.EqualValues(t, 199, rows[199][0])
	require.False(t, complete)
	require.Equal(t, map[string]int64{"rows": 380}, left)

	in := sqlBody(10, 4)
	out, complete, left, err = cutAnswer(in, true)
	require.NoError(t, err)
	require.JSONEq(t, string(in), string(out))
	require.True(t, complete)
	require.Nil(t, left)

	out, complete, left, err = cutAnswer(sqlBody(200, 4), true)
	require.NoError(t, err)
	require.Len(t, rowsOf(t, out), 200, "exactly the most rows is whole")
	require.True(t, complete)
	require.Nil(t, left)

	out, complete, left, err = cutAnswer(sqlBody(50, 4096), true)
	require.NoError(t, err)
	require.True(t, json.Valid(out))
	require.LessOrEqual(t, len(out), askMaxBytes)
	kept := len(rowsOf(t, out))
	require.Greater(t, kept, 10)
	require.Less(t, kept, 50)
	require.False(t, complete)
	require.Equal(t, map[string]int64{"rows": int64(50 - kept)}, left)
	one := len(sqlBody(1, 4096)) - len(sqlBody(0, 4096))
	require.Greater(t, len(out)+one+1, askMaxBytes, "one more row would not have fitted")

	// Review Focus 3: the first row alone is over the limit.
	out, complete, left, err = cutAnswer(sqlBody(3, 70<<10), true)
	require.NoError(t, err)
	require.True(t, json.Valid(out))
	require.Empty(t, rowsOf(t, out))
	require.False(t, complete)
	require.Equal(t, map[string]int64{"rows": 3}, left)

	out, complete, left, err = cutAnswer(sqlBody(0, 0), true)
	require.NoError(t, err)
	require.Empty(t, rowsOf(t, out))
	require.True(t, complete)
	require.Nil(t, left)
}

func toolBody(result string) []byte { return []byte(`{"result":` + result + `}`) }

func TestCutAnswerToolResults(t *testing.T) {
	var items []string
	for i := range 300 {
		items = append(items, fmt.Sprintf(`{"i":%d,"v":%q}`, i, strings.Repeat("y", 500)))
	}
	out, complete, left, err := cutAnswer(toolBody("["+strings.Join(items, ",")+"]"), false)
	require.NoError(t, err)
	require.LessOrEqual(t, len(out), askMaxBytes)
	var got []map[string]any
	require.NoError(t, json.Unmarshal(out, &got), "whole items only")
	require.Greater(t, len(got), 50)
	require.EqualValues(t, 0, got[0]["i"])
	require.EqualValues(t, len(got)-1, got[len(got)-1]["i"])
	require.False(t, complete)
	require.Equal(t, map[string]int64{"items": int64(300 - len(got))}, left)

	out, complete, left, err = cutAnswer(toolBody(`[1,2,3]`), false)
	require.NoError(t, err)
	require.JSONEq(t, `[1,2,3]`, string(out))
	require.True(t, complete)
	require.Nil(t, left)

	out, complete, left, err = cutAnswer(toolBody(`["`+strings.Repeat("z", 70<<10)+`"]`), false)
	require.NoError(t, err)
	require.JSONEq(t, `[]`, string(out), "a first item over the limit leaves an empty list")
	require.False(t, complete)
	require.Equal(t, map[string]int64{"items": 1}, left)

	// A string whose three-byte rune straddles the limit, with characters JSON escapes before it.
	text := "say \"hi\"\n" + strings.Repeat("a", askMaxBytes-20) + strings.Repeat("€", 12000)
	enc, _ := json.Marshal(text)
	out, complete, left, err = cutAnswer(toolBody(string(enc)), false)
	require.NoError(t, err)
	require.LessOrEqual(t, len(out), askMaxBytes)
	var s string
	require.NoError(t, json.Unmarshal(out, &s))
	require.True(t, utf8.ValidString(s))
	require.True(t, strings.HasPrefix(text, s), "the leading part, cut between characters")
	require.NotContains(t, s, "�")
	require.False(t, complete)
	require.Equal(t, map[string]int64{"bytes": int64(len(text) - len(s))}, left)
	require.Less(t, len(text)-len(s), len(text)-askMaxBytes+64, "nearly all that fits is kept")

	big := `{"v":"` + strings.Repeat("o", 70<<10) + `"}`
	_, _, _, err = cutAnswer(toolBody(big), false)
	require.ErrorIs(t, err, errTooLarge, "an object cannot be cut")
	_, _, _, err = cutAnswer(toolBody(strings.Repeat("7", 70<<10)), false)
	require.ErrorIs(t, err, errTooLarge)

	small := `{"total":12,"by":{"web":7,"tv":5}}`
	out, complete, left, err = cutAnswer(toolBody(small), false)
	require.NoError(t, err)
	require.JSONEq(t, small, string(out))
	require.True(t, complete)
	require.Nil(t, left)

	for _, v := range []string{`null`, `true`, `12.5`, `""`, `"<b>&</b>"`} {
		out, complete, _, err = cutAnswer(toolBody(v), false)
		require.NoError(t, err, v)
		require.JSONEq(t, v, string(out), v)
		require.True(t, complete, v)
	}
}

func TestCutAnswerRefusesWhatIsNoAnswer(t *testing.T) {
	for _, body := range []string{``, `{`, `[]`, `{"rows":7}`, `{"columns":[]}`} {
		_, _, _, err := cutAnswer([]byte(body), true)
		require.Error(t, err, "sql %q", body)
		require.NotErrorIs(t, err, errTooLarge)
	}
	for _, body := range []string{``, `{`, `{}`, `[]`} {
		_, _, _, err := cutAnswer([]byte(body), false)
		require.Error(t, err, "tool %q", body)
	}
}

// An answer that only looked large as its source sent it, and fits once it is written compactly,
// is complete: nothing was left out, so nothing says it was cut.
func TestCutAnswerThatLosesNothingIsComplete(t *testing.T) {
	// A text of escapes the source spelled out at six bytes each.
	text := strings.Repeat("é", 12000)
	out, complete, left, err := cutAnswer(toolBody(`"`+strings.Repeat(`é`, 12000)+`"`), false)
	require.NoError(t, err)
	require.True(t, complete)
	require.Nil(t, left)
	var got string
	require.NoError(t, json.Unmarshal(out, &got))
	require.Equal(t, text, got)

	// A list padded with white space.
	out, complete, left, err = cutAnswer(toolBody("["+strings.Repeat(" 1 ,"+strings.Repeat(" ", 100), 999)+" 1 ]"), false)
	require.NoError(t, err)
	require.True(t, complete)
	require.Nil(t, left)
	var items []int
	require.NoError(t, json.Unmarshal(out, &items))
	require.Len(t, items, 1000)
}

// What is kept is measured as any JSON encoder may write it: one that escapes <, > and & for HTML
// writes six bytes for each, and the answer must fit then too.
func TestCutAnswerFitsWhenEscapedForHTML(t *testing.T) {
	escaped := func(out []byte) int {
		var b strings.Builder
		var v any
		require.NoError(t, json.Unmarshal(out, &v))
		require.NoError(t, json.NewEncoder(&b).Encode(v))
		return b.Len() - 1
	}
	out, complete, left, err := cutAnswer(toolBody(`"`+strings.Repeat("<&>", 30000)+`"`), false)
	require.NoError(t, err)
	require.False(t, complete)
	require.LessOrEqual(t, escaped(out), askMaxBytes)
	require.Greater(t, escaped(out), askMaxBytes-8, "and nearly all that fits")
	var text string
	require.NoError(t, json.Unmarshal(out, &text))
	require.EqualValues(t, 90000-len(text), left["bytes"])

	var b strings.Builder
	b.WriteString("[")
	for i := range 2000 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"` + strings.Repeat("<&>", 20) + `"`)
	}
	b.WriteString("]")
	out, complete, left, err = cutAnswer(toolBody(b.String()), false)
	require.NoError(t, err)
	require.False(t, complete)
	require.LessOrEqual(t, escaped(out), askMaxBytes)
	var items []string
	require.NoError(t, json.Unmarshal(out, &items))
	require.EqualValues(t, 2000-len(items), left["items"])
	require.Greater(t, len(items), 150)

	out, complete, _, err = cutAnswer([]byte(`{"columns":[{"name":"i","type":"int"},{"name":"v","type":"string"}],"rows":[`+strings.TrimSuffix(strings.Repeat(`[1,"`+strings.Repeat("<&>", 200)+`"],`, 150), ",")+`]}`), true)
	require.NoError(t, err)
	require.False(t, complete)
	require.LessOrEqual(t, escaped(out), askMaxBytes)
}

// The items left out are counted whatever they hold: brackets, commas and quotes inside an item
// are the item's own.
func TestCutAnswerCountsNestedItemsLeftOut(t *testing.T) {
	item := `{"a":[1,2,{"b":"x, ] } \" y \\"}],"c":"` + strings.Repeat("z", 3000) + `"}`
	out, complete, left, err := cutAnswer(toolBody("["+strings.TrimSuffix(strings.Repeat(item+" , ", 100), " , ")+"]"), false)
	require.NoError(t, err)
	require.False(t, complete)
	var items []map[string]any
	require.NoError(t, json.Unmarshal(out, &items))
	require.Greater(t, len(items), 10)
	require.EqualValues(t, 100-len(items), left["items"])
}

// Cutting a long list keeps what it returns and counts the rest: it does not hold every item.
func TestCutAnswerListDoesNotHoldEveryItem(t *testing.T) {
	body := toolBody("[" + strings.TrimSuffix(strings.Repeat("1,", 512<<10), ",") + "]")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	out, complete, left, err := cutAnswer(body, false)
	runtime.ReadMemStats(&after)
	require.NoError(t, err)
	require.False(t, complete)
	require.LessOrEqual(t, len(out), askMaxBytes)
	require.EqualValues(t, 512<<10-(len(out)-1)/2, left["items"])
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(8<<20), "a 1 MiB list is cut in a few times its size")
}

// A sum over a drop's documents says how many it skipped, and a cut answer still says so.
func TestCutAnswerKeepsWhatASumSkipped(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"columns":[{"name":"place","type":"json"},{"name":"sum_amount","type":"number"}],"rows":[`)
	for i := range 230 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `["place %d",%d]`, i, i)
	}
	b.WriteString(`],"skipped":4}`)
	out, complete, leftOut, err := cutAnswer([]byte(b.String()), true)
	require.NoError(t, err)
	require.False(t, complete)
	require.Equal(t, map[string]int64{"rows": 30}, leftOut)
	var got struct {
		Rows    []json.RawMessage
		Skipped int
	}
	require.NoError(t, json.Unmarshal(out, &got), string(out))
	require.Len(t, got.Rows, 200)
	require.Equal(t, 4, got.Skipped)
	require.LessOrEqual(t, wire(out), askMaxBytes)
}
