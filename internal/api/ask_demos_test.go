package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/demos"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// demoQueries is the queries file a demo ships.
func demoQueries(t *testing.T, id string) string {
	t.Helper()
	for _, d := range demos.All {
		if d.ID() == id {
			site, err := demos.Build(d, demos.Links{})
			require.NoError(t, err)
			require.Contains(t, site, connector.QueriesPath)
			return string(site[connector.QueriesPath])
		}
	}
	t.Fatalf("no demo %s", id)
	return ""
}

// doc writes one document of slug's drop, as its owner.
func (f *fixture) doc(t *testing.T, slug, collection, id, data string) {
	t.Helper()
	ctx := context.Background()
	d, err := f.st.Drops().GetBySlug(ctx, slug)
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 20000, MaxBytesPerDrop: 64 << 20, MaxDocBytes: 64 << 10}
	_, err = f.st.Docs().Create(ctx, &store.Doc{DropID: d.ID, Collection: collection, ID: id, Data: json.RawMessage(data),
		CreatedBy: d.OwnerID, UpdatedBy: d.OwnerID, CreatedAt: f.now, UpdatedAt: f.now}, store.Actor{UserID: d.OwnerID}, lim)
	require.NoError(t, err)
}

func (f *fixture) rows(t *testing.T, slug, name string) []any {
	t.Helper()
	code, out, body := f.ask(t, "bob", slug, name, `{}`)
	require.Equal(t, http.StatusOK, code, body)
	return out["result"].(map[string]any)["rows"].([]any)
}

// The all-hands page keeps its sample questions in the page. Marking one answered or open saves
// its state alone, under the sample's id, with no text. Such a record is not a question someone
// asked, and neither query answers it.
func TestTheAllHandsDemoAnswersTheQuestionsPeopleAsked(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", demoQueries(t, "all-hands"))
	f.doc(t, "lunch", "questions", "q1", `{"text":"When do we ship?","answered":false}`)
	f.doc(t, "lunch", "questions", "q2", `{"text":"Who is on call?","answered":true}`)
	f.doc(t, "lunch", "questions", "sample-1", `{"answered":false}`)
	f.doc(t, "lunch", "questions", "sample-2", `{"answered":true}`)

	open := f.rows(t, "lunch", "open_questions")
	require.Len(t, open, 1)
	require.Equal(t, "When do we ship?", open[0].([]any)[0])
	require.ElementsMatch(t, []any{[]any{false, float64(1)}, []any{true, float64(1)}}, f.rows(t, "lunch", "questions_by_state"))
}

// The retro's two queries read one collection: notes by column, and the actions.
func TestTheRetroDemoTellsNotesFromActions(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", demoQueries(t, "retro"))
	f.doc(t, "lunch", "cards", "n1", `{"kind":"note","text":"Fast review","lane":0}`)
	f.doc(t, "lunch", "cards", "n2", `{"kind":"note","text":"Slow builds","lane":1}`)
	f.doc(t, "lunch", "cards", "n3", `{"kind":"note","text":"Flaky test","lane":1}`)
	// A note in a column the board does not have is not on the board.
	f.doc(t, "lunch", "cards", "n4", `{"kind":"note","text":"Off the board","lane":7}`)
	f.doc(t, "lunch", "cards", "a1", `{"kind":"action","text":"Cache the build","done":true}`)
	f.doc(t, "lunch", "cards", "a2", `{"kind":"action","text":"Fix the test"}`)

	require.Equal(t, []any{[]any{float64(0), float64(1)}, []any{float64(1), float64(2)}}, f.rows(t, "lunch", "notes_per_column"))
	actions := f.rows(t, "lunch", "actions")
	require.Len(t, actions, 2)
	var texts []any
	for _, a := range actions {
		texts = append(texts, a.([]any)[0])
	}
	require.ElementsMatch(t, []any{"Cache the build", "Fix the test"}, texts)
}

// The review counts a vote for a or b, and nothing else saved in the collection.
func TestTheReviewDemoCountsVotesForTheTwoDesigns(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", demoQueries(t, "review"))
	f.doc(t, "lunch", "votes", "u1", `{"choice":"a"}`)
	f.doc(t, "lunch", "votes", "u2", `{"choice":"b"}`)
	f.doc(t, "lunch", "votes", "u3", `{"choice":"b"}`)
	f.doc(t, "lunch", "votes", "u4", `{"choice":"c"}`)
	// Votes, then the members who cast them: the fixture writes every document as the drop's owner.
	require.Equal(t, []any{[]any{"b", float64(2), float64(1)}, []any{"a", float64(1), float64(1)}}, f.rows(t, "lunch", "design_votes"))
}

func TestTheLunchDemoCountsSeatsByDay(t *testing.T) {
	f := docsAPI(t)
	f.publishQueries(t, "lunch", demoQueries(t, "lunch"))
	f.doc(t, "lunch", "guests", "u1", `{"date":"2026-12-17","draw":0}`)
	f.doc(t, "lunch", "guests", "u2", `{"date":"2026-12-18","draw":7}`)
	f.doc(t, "lunch", "guests", "u3", `{"date":"2026-12-18","draw":0}`)
	require.Equal(t, []any{[]any{"2026-12-18", float64(2)}, []any{"2026-12-17", float64(1)}}, f.rows(t, "lunch", "seats_by_day"))
}
