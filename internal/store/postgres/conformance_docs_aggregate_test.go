package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// seedOrders writes nine orders: three places and one order with none, two with an amount that is
// text.
func seedOrders(t *testing.T, s store.Store, dropID, by string) {
	t.Helper()
	lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 4096}
	for i, data := range []string{
		`{"place":"Taco Truck","amount":10}`, `{"place":"Taco Truck","amount":5.5}`, `{"place":"Taco Truck","amount":"n/a"}`,
		`{"place":"Pho","amount":7}`, `{"place":"Pho","amount":3}`,
		`{"place":"Salad Bar","amount":2}`, `{"place":"Salad Bar","amount":"two"}`, `{"place":"Salad Bar","amount":1}`,
		`{"amount":4}`,
	} {
		at := T.Add(time.Duration(i) * time.Second)
		_, err := s.Docs().Create(context.Background(), &store.Doc{DropID: dropID, Collection: "orders", ID: fmt.Sprintf("o%d", i), Data: raw(data),
			CreatedBy: by, UpdatedBy: by, CreatedAt: at, UpdatedAt: at}, store.Actor{UserID: by}, lim)
		require.NoError(t, err)
	}
}

// groupsText is the groups as lines of group, count and values, for one comparison.
func groupsText(gs []store.DocGroup) []string {
	out := make([]string, 0, len(gs))
	for _, g := range gs {
		line := fmt.Sprintf("%s %d", g.Group, g.Count)
		for _, v := range g.Values {
			line += " " + string(v)
		}
		out = append(out, line)
	}
	return out
}

// number is a JSON number's value, so 15.5 and 15.50 are one.
func number(t *testing.T, v json.RawMessage) float64 {
	t.Helper()
	var f float64
	require.NoError(t, json.Unmarshal(v, &f), string(v))
	return f
}

func testDocAggregate(t *testing.T, open Opener) {
	s := openStore(t, open)
	ctx := context.Background()
	_, member, st := docDrop(t, s)
	seedOrders(t, s, st.ID, member.ID)
	docs := s.Docs()

	t.Run("counts per group, null first, in the store's order of the value", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Count: true})
		require.NoError(t, err)
		require.Equal(t, []string{`null 1`, `"Pho" 2`, `"Salad Bar" 3`, `"Taco Truck" 3`}, groupsText(gs))
		require.Zero(t, skipped, "nothing is summed, so nothing is skipped")
	})
	t.Run("sums numbers and counts the rest", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}}})
		require.NoError(t, err)
		require.Len(t, gs, 4)
		sums := map[string]float64{}
		for _, g := range gs {
			require.Len(t, g.Values, 1)
			sums[string(g.Group)] = number(t, g.Values[0])
		}
		require.Equal(t, map[string]float64{`null`: 4, `"Pho"`: 10, `"Salad Bar"`: 3, `"Taco Truck"`: 15.5}, sums)
		require.EqualValues(t, 2, skipped)
	})
	t.Run("min, max and avg", func(t *testing.T) {
		gs, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Where: []store.DocCond{{Field: "place", Op: "eq", Value: raw(`"Taco Truck"`)}},
			Aggs: []store.DocAgg{{Fn: "min", Field: "amount"}, {Fn: "max", Field: "amount"}, {Fn: "avg", Field: "amount"}}})
		require.NoError(t, err)
		require.Len(t, gs, 1, "the filter runs before the grouping")
		require.Equal(t, 5.5, number(t, gs[0].Values[0]))
		require.Equal(t, 10.0, number(t, gs[0].Values[1]))
		require.Equal(t, 7.75, number(t, gs[0].Values[2]))
		require.EqualValues(t, 3, gs[0].Count)
	})
	t.Run("a group with no number has null", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Where: []store.DocCond{{Field: "amount", Op: "in", Value: raw(`["n/a","two"]`)}},
			Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}, {Fn: "avg", Field: "missing"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 2 null null`}, groupsText(gs))
		require.EqualValues(t, 2, skipped, "a document is skipped once, and a field it does not have is not a skip")
	})
	t.Run("a document with two fields that are not numbers is skipped once", func(t *testing.T) {
		lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 4096}
		for i, data := range []string{`{"a":"x","b":"y"}`, `{"a":null}`, `{"b":2}`, `{"a":[1],"b":3}`} {
			_, err := docs.Create(ctx, &store.Doc{DropID: st.ID, Collection: "pairs", ID: fmt.Sprintf("p%d", i), Data: raw(data), CreatedBy: member.ID, UpdatedBy: member.ID, CreatedAt: T, UpdatedAt: T},
				store.Actor{UserID: member.ID}, lim)
			require.NoError(t, err)
		}
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "pairs", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "sum", Field: "a"}, {Fn: "sum", Field: "b"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 4 null 5`}, groupsText(gs))
		require.EqualValues(t, 2, skipped, "the text pair once, the list once; null and a missing field are not skips")
	})
	t.Run("stops once the groups are over the bytes it may read", func(t *testing.T) {
		q := store.DocAggregate{GroupBy: "place", Count: true}
		gs, _, err := docs.Aggregate(ctx, st.ID, "orders", q)
		require.NoError(t, err)
		size := int64(0)
		for _, g := range gs {
			size += int64(len(g.Group))
		}
		q.MaxBytes = size
		_, _, err = docs.Aggregate(ctx, st.ID, "orders", q)
		require.NoError(t, err, "exactly the bytes it may read")
		q.MaxBytes = size - 1
		_, _, err = docs.Aggregate(ctx, st.ID, "orders", q)
		require.ErrorIs(t, err, store.ErrAggregateTooLarge)
	})
	t.Run("without a group it is one row", func(t *testing.T) {
		gs, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Count: true})
		require.NoError(t, err)
		require.Equal(t, []string{`null 9`}, groupsText(gs))
	})
	t.Run("orders by count and by a sum", func(t *testing.T) {
		gs, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Count: true, OrderBy: "count", Desc: true})
		require.NoError(t, err)
		require.Equal(t, []string{`"Salad Bar" 3`, `"Taco Truck" 3`, `"Pho" 2`, `null 1`}, groupsText(gs), "equal counts keep the order of the value")
		gs, _, err = docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}}, OrderBy: "sum:amount"})
		require.NoError(t, err)
		require.Equal(t, []string{`"Salad Bar"`, `null`, `"Pho"`, `"Taco Truck"`}, []string{string(gs[0].Group), string(gs[1].Group), string(gs[2].Group), string(gs[3].Group)})
		gs, _, err = docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Count: true, OrderBy: "place", Desc: true})
		require.NoError(t, err)
		require.Equal(t, `"Taco Truck"`, string(gs[0].Group))
		_, _, err = docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Count: true, OrderBy: "sum:amount"})
		require.Error(t, err, "an order by a sum the read does not make")
	})
	t.Run("a limit keeps the first groups and still counts every skip", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{GroupBy: "place", Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}}, Limit: 2})
		require.NoError(t, err)
		require.Len(t, gs, 2)
		require.EqualValues(t, 2, skipped)
	})
	t.Run("an empty collection", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "nothing", store.DocAggregate{GroupBy: "place", Count: true})
		require.NoError(t, err)
		require.Empty(t, gs)
		require.Zero(t, skipped)
		gs, _, err = docs.Aggregate(ctx, st.ID, "nothing", store.DocAggregate{Count: true, Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 0 null`}, groupsText(gs))
	})
	t.Run("reads only its drop", func(t *testing.T) {
		other := newDrop(st.OwnerID, "other")
		require.NoError(t, s.Drops().Create(ctx, other))
		seedOrders(t, s, other.ID, member.ID)
		gs, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Count: true})
		require.NoError(t, err)
		require.Equal(t, []string{`null 9`}, groupsText(gs))
	})
	t.Run("numbers that are equal are one group", func(t *testing.T) {
		lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 4096}
		for i, data := range []string{`{"n":1}`, `{"n":1.0}`, `{"n":"1"}`, `{"n":true}`, `{"n":null}`} {
			_, err := docs.Create(ctx, &store.Doc{DropID: st.ID, Collection: "mixed", ID: fmt.Sprintf("m%d", i), Data: raw(data), CreatedBy: member.ID, UpdatedBy: member.ID, CreatedAt: T, UpdatedAt: T},
				store.Actor{UserID: member.ID}, lim)
			require.NoError(t, err)
		}
		gs, _, err := docs.Aggregate(ctx, st.ID, "mixed", store.DocAggregate{GroupBy: "n", Count: true})
		require.NoError(t, err)
		require.Len(t, gs, 4)
		require.Equal(t, `null 1`, groupsText(gs)[0])
		require.Equal(t, `true 1`, groupsText(gs)[1])
		require.EqualValues(t, 2, gs[2].Count, "1 and 1.0")
		require.Equal(t, `"1" 1`, groupsText(gs)[3])
	})
	t.Run("counts the different values of a field", func(t *testing.T) {
		gs, skipped, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Count: true,
			Aggs: []store.DocAgg{{Fn: "sum", Field: "amount"}, {Fn: "count_distinct", Field: "place"}}})
		require.NoError(t, err)
		require.Len(t, gs, 1)
		require.EqualValues(t, 9, gs[0].Count)
		require.Equal(t, "3", string(gs[0].Values[1]), "three places: an order with none is not a value")
		require.EqualValues(t, 2, skipped, "the sum skips two, the distinct count none")

		gs, skipped, err = docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "amount"}}})
		require.NoError(t, err)
		require.Equal(t, "9", string(gs[0].Values[0]), "text is a value like any other")
		require.Zero(t, skipped, "a distinct count has no wrong type to skip")
	})
	t.Run("a distinct count per group, of who wrote the documents, and as the order", func(t *testing.T) {
		lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 4096}
		owner := st.OwnerID
		for i, d := range []struct{ place, by string }{{"Pho", member.ID}, {"Pho", member.ID}, {"Salad Bar", member.ID}, {"Taco Truck", owner}, {"Taco Truck", member.ID}, {"Taco Truck", owner}} {
			_, err := docs.Create(ctx, &store.Doc{DropID: st.ID, Collection: "visits", ID: fmt.Sprintf("v%d", i), Data: raw(fmt.Sprintf(`{"place":%q}`, d.place)),
				CreatedBy: d.by, UpdatedBy: member.ID, CreatedAt: T, UpdatedAt: T}, store.Actor{UserID: d.by}, lim)
			require.NoError(t, err)
		}
		q := store.DocAggregate{GroupBy: "place", Count: true, Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "createdBy"}},
			OrderBy: "count_distinct:createdBy", Desc: true}
		gs, _, err := docs.Aggregate(ctx, st.ID, "visits", q)
		require.NoError(t, err)
		require.Equal(t, []string{`"Taco Truck" 3 2`, `"Pho" 2 1`, `"Salad Bar" 1 1`}, groupsText(gs), "groups that tie keep the order of their value")

		// The owner changes every document a member wrote: two creators, one who changed them last.
		for _, id := range []string{"v0", "v1", "v2", "v4"} {
			_, err := docs.Patch(ctx, st.ID, "visits", id, raw(`{"seen":true}`), store.Actor{UserID: owner, Editor: true}, T.Add(time.Minute), lim)
			require.NoError(t, err)
		}

		gs, _, err = docs.Aggregate(ctx, st.ID, "visits", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "updatedBy"}, {Fn: "count_distinct", Field: "createdBy"}, {Fn: "count_distinct", Field: "place"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 6 1 2 3`}, groupsText(gs))

		// The group's own field: every group holds one value of it.
		gs, _, err = docs.Aggregate(ctx, st.ID, "visits", store.DocAggregate{GroupBy: "place", Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "place"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`"Pho" 2 1`, `"Salad Bar" 1 1`, `"Taco Truck" 3 1`}, groupsText(gs))
	})
	t.Run("values of different types are different values", func(t *testing.T) {
		lim := store.DocLimits{MaxCollectionsPerDrop: 10, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 4096}
		for i, data := range []string{`{"v":1}`, `{"v":1.0}`, `{"v":"1"}`, `{"v":[1]}`, `{"v":[1]}`, `{"v":null}`, `{}`} {
			_, err := docs.Create(ctx, &store.Doc{DropID: st.ID, Collection: "kinds", ID: fmt.Sprintf("k%d", i), Data: raw(data), CreatedBy: member.ID, UpdatedBy: member.ID, CreatedAt: T, UpdatedAt: T},
				store.Actor{UserID: member.ID}, lim)
			require.NoError(t, err)
		}
		gs, _, err := docs.Aggregate(ctx, st.ID, "kinds", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "v"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 7 3`}, groupsText(gs), "the number 1 (twice), the text 1 and the list: null and a missing field are no value")
	})
	t.Run("an empty collection counts no values", func(t *testing.T) {
		gs, _, err := docs.Aggregate(ctx, st.ID, "nothing", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "count_distinct", Field: "place"}}})
		require.NoError(t, err)
		require.Equal(t, []string{`null 0 0`}, groupsText(gs))
	})
	t.Run("a distinct count reads a field or who wrote the document, no other column", func(t *testing.T) {
		for _, f := range []string{"id", "rev", "createdAt", "updatedAt"} {
			_, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "count_distinct", Field: f}}})
			require.ErrorContains(t, err, "a distinct count reads a field, createdBy or updatedBy, not "+f)
		}
	})
	t.Run("an unknown function is refused", func(t *testing.T) {
		_, _, err := docs.Aggregate(ctx, st.ID, "orders", store.DocAggregate{Aggs: []store.DocAgg{{Fn: "median", Field: "amount"}}})
		require.Error(t, err)
	})
}
