package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// betweenStore runs a hook just before the listed queries are read, once: what a request sees when
// a drop changes between the handler's own read of it and the store's read of its queries.
type betweenStore struct {
	store.Store
	before func()
	// after changes the rows a read returned, as a drop read a moment later than its queries does.
	after func([]store.ListedQuery)
	// everywhere counts the searches of every drop on the instance.
	everywhere int
}

type betweenRepo struct {
	store.ConnectorRepo
	s *betweenStore
}

func (s *betweenStore) Connectors() store.ConnectorRepo {
	return betweenRepo{ConnectorRepo: s.Store.Connectors(), s: s}
}

func (s *betweenStore) fire() {
	if f := s.before; f != nil {
		s.before = nil
		f()
	}
}

func (r betweenRepo) ListedByDrop(ctx context.Context, dropID string, now time.Time) ([]store.ListedQuery, error) {
	r.s.fire()
	rows, err := r.ConnectorRepo.ListedByDrop(ctx, dropID, now)
	if r.s.after != nil {
		r.s.after(rows)
	}
	return rows, err
}

func (r betweenRepo) SearchListed(ctx context.Context, question string, now time.Time, limit, offset int) ([]store.ListedQuery, error) {
	r.s.everywhere++
	rows, err := r.ConnectorRepo.SearchListed(ctx, question, now, limit, offset)
	if r.s.after != nil {
		r.s.after(rows)
	}
	return rows, err
}

// A drop made private while its listed queries are being read lists nothing to someone who may no
// longer open it: the access that counts is to the drop as it was read with its queries.
func TestFindDoesNotListADropMadePrivateMeanwhile(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	id := sqlSource(t, f)
	d := listOn(t, f, "board", id, lq{name: "signups", description: "Sign-ups per channel."})
	code, matches, _ := f.find(t, "bob", "", "board")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"board/signups"}, found(matches), "bob may open the drop as it starts")

	inner := f.deps.Store
	bs := &betweenStore{Store: inner, before: func() {
		require.NoError(t, inner.Drops().SetVisibility(context.Background(), d.ID, store.VisibilityPrivate, f.now))
	}}
	f.deps.Store = bs
	f.h = New(f.deps)
	code, matches, _ = f.find(t, "bob", "", "board")
	require.Equal(t, http.StatusOK, code)
	require.Empty(t, matches, "the drop went private before its queries were read")
}

// A query is listed only with the drop whose live version it belongs to. A drop that was read a
// moment after its queries, with another version live by then, lists none of the earlier ones:
// they may be from a time the caller could not open it.
func TestFindListsOnlyQueriesOfTheVersionReadWithTheDrop(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	id := sqlSource(t, f)
	listOn(t, f, "board", id, lq{name: "signups", description: "Sign-ups per channel."})
	other := "D-another-version"
	bs := &betweenStore{Store: f.deps.Store, after: func(rows []store.ListedQuery) {
		for i := range rows {
			rows[i].Drop.CurrentDeployID = &other
		}
	}}
	f.deps.Store = bs
	f.h = New(f.deps)
	_, matches, _ := f.find(t, "bob", "", "board")
	require.Empty(t, matches, "by the drop")
	_, matches, _ = f.find(t, "bob", "sign-ups", "")
	require.Empty(t, matches, "by a question")
}

// A question asked of one drop searches that drop, not every drop on the instance.
func TestFindInOneDropSearchesThatDrop(t *testing.T) {
	f := newFixture(t)
	withListed(t, f)
	id := sqlSource(t, f)
	listOn(t, f, "board", id, lq{name: "signups", description: "Sign-ups per channel."}, lq{name: "churn", description: "Churn per month."})
	listOn(t, f, "other", id, lq{name: "signups", description: "Sign-ups per channel."})
	bs := &betweenStore{Store: f.deps.Store}
	f.deps.Store = bs
	f.h = New(f.deps)
	code, matches, _ := f.find(t, "bob", "sign-ups", "board")
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []string{"board/signups"}, found(matches))
	require.Zero(t, bs.everywhere)
	_, matches, _ = f.find(t, "bob", "sign-ups", "nowhere")
	require.Empty(t, matches)
	require.Zero(t, bs.everywhere, "a drop that is not there is not searched for either")
}
