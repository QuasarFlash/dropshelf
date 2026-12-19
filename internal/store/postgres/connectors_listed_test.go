package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// listing is one listed query of a version under test.
type listing struct {
	name, description string
	unlisted          bool
}

// liveListings gives d a new live version holding qs, each approved, and answers the version.
func (f *connectorFixture) liveListings(t *testing.T, d *store.Drop, qs ...listing) *store.Deploy {
	t.Helper()
	ctx := context.Background()
	dep := &store.Deploy{ID: newID(), DropID: d.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
	require.NoError(t, f.s.Deploys().Create(ctx, dep))
	rows := make([]store.DropQuery, 0, len(qs))
	for _, q := range qs {
		rows = append(rows, store.DropQuery{DeployID: dep.ID, Name: q.name, SourceID: f.src.ID, SQL: "SELECT 1", SQLHash: "h-" + q.name,
			Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`), Listed: !q.unlisted, Description: q.description, Note: "note of " + q.name})
		_, err := f.s.Connectors().EnsureApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: f.src.ID, SQLHash: "h-" + q.name,
			State: store.QueryApproved, DecidedAt: T, FirstName: q.name})
		require.NoError(t, err)
	}
	require.NoError(t, f.s.Connectors().PutDeployQueries(ctx, dep.ID, rows))
	f.goLive(t, d, dep)
	return dep
}

func (f *connectorFixture) goLive(t *testing.T, d *store.Drop, dep *store.Deploy) {
	t.Helper()
	ctx := context.Background()
	now, err := f.s.Drops().Get(ctx, d.ID)
	require.NoError(t, err)
	moved, err := f.s.Drops().SetCurrentDeploy(ctx, d.ID, dep.ID, now.CurrentDeployID, T)
	require.NoError(t, err)
	require.True(t, moved)
}

func (f *connectorFixture) newDrop(t *testing.T, slug, name string) *store.Drop {
	t.Helper()
	d := newDrop(f.owner.ID, slug)
	if name != "" {
		d.Name = &name
	}
	require.NoError(t, f.s.Drops().Create(context.Background(), d))
	return d
}

// names reads a search's answer as drop/query, in the order it came.
func names(t *testing.T) func([]store.ListedQuery, error) []string {
	return func(got []store.ListedQuery, err error) []string {
		t.Helper()
		require.NoError(t, err)
		out := []string{}
		for _, l := range got {
			out = append(out, l.Drop.Slug+"/"+l.Query.Name)
		}
		return out
	}
}

func TestSearchListedFindsOnlyLiveListings(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	old := f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."})
	f.liveListings(t, f.drop, listing{name: "churn", description: "Leavers per month."}, listing{name: "signups", description: "Signups per month."},
		listing{name: "hidden", description: "Signups in secret.", unlisted: true})

	require.Equal(t, []string{"sales-board/signups"}, names(t)(c.SearchListed(ctx, "signups", T, 50, 0)), "a query that is not listed is not found")
	got, err := c.SearchListed(ctx, "leavers", T, 50, 0)
	require.NoError(t, err)
	require.Len(t, got, 1, "the live version's words for churn, not the older version's")
	require.Equal(t, f.src.Name, got[0].Source.Name)
	require.Equal(t, f.drop.ID, got[0].Drop.ID)
	require.Equal(t, "Leavers per month.", got[0].Query.Description)
	require.Equal(t, "note of churn", got[0].Query.Note)
	require.True(t, got[0].Query.Listed)

	f.goLive(t, f.drop, old) // a rollback
	require.Empty(t, names(t)(c.SearchListed(ctx, "leavers", T, 50, 0)))
	require.Empty(t, names(t)(c.SearchListed(ctx, "signups", T, 50, 0)))
	got, err = c.ListedByDrop(ctx, f.drop.ID, T)
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "Churn per month.", got[0].Query.Description, "the version it went back to")
}

func TestSearchListedLeavesOut(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()

	deleted := f.newDrop(t, "gone", "")
	f.liveListings(t, deleted, listing{name: "churn", description: "Churn here."})
	require.NoError(t, f.s.Drops().SoftDelete(ctx, deleted.ID, store.ReasonDeleted, T))

	expired := f.newDrop(t, "old", "")
	f.liveListings(t, expired, listing{name: "churn", description: "Churn here."})

	for _, state := range []string{store.QueryPending, store.QueryDenied, store.QueryBlocked} {
		d := f.newDrop(t, "state-"+state, "")
		f.liveListings(t, d, listing{name: "churn", description: "Churn here."})
		require.NoError(t, c.SetApproval(ctx, &store.QueryApproval{DropID: d.ID, SourceID: f.src.ID, SQLHash: "h-churn", State: state, DecidedAt: T, FirstName: "churn"}))
	}

	denied := f.newDrop(t, "refused", "")
	f.liveListings(t, denied, listing{name: "churn", description: "Churn here."})
	require.NoError(t, c.DenyListing(ctx, denied.ID, "churn", f.owner.ID, "not this one", T))

	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn here."})

	after := T.Add(8 * 24 * time.Hour) // every fixture drop expires seven days after T
	require.NoError(t, f.s.Drops().SetRetention(ctx, f.drop.ID, nil, nil, T))
	require.Equal(t, []string{"sales-board/churn"}, names(t)(c.SearchListed(ctx, "churn", after, 50, 0)), "an expired drop is left out, one kept forever is not")
	require.Equal(t, []string{"old/churn", "sales-board/churn"}, names(t)(c.SearchListed(ctx, "churn", T, 50, 0)), "deleted, undecided and denied are left out before it expires too")
	require.Empty(t, names(t)(c.ListedByDrop(ctx, expired.ID, after)))
	require.Empty(t, names(t)(c.ListedByDrop(ctx, denied.ID, T)))
	require.Empty(t, names(t)(c.ListedByDrop(ctx, deleted.ID, T)))
}

func TestSearchListedOrder(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	titled := f.newDrop(t, "aaa-board", "Churn board")
	f.liveListings(t, titled, listing{name: "totals", description: "Customers per month."})
	f.liveListings(t, f.drop, listing{name: "monthly", description: "Churn per month."}, listing{name: "churn_rate", description: "Rate of leaving."})
	twin := f.newDrop(t, "bbb-board", "")
	f.liveListings(t, twin, listing{name: "monthly", description: "Churn per month."})

	got := names(t)(c.SearchListed(ctx, "churn", T, 50, 0))
	require.Equal(t, []string{"bbb-board/monthly", "sales-board/churn_rate", "sales-board/monthly", "aaa-board/totals"}, got,
		"a description's or a name's match comes before a title's, and equal matches by slug, then by name")
	require.Equal(t, got[1:3], names(t)(c.SearchListed(ctx, "churn", T, 2, 1)), "limit and offset page the same order")
	require.Equal(t, []string{"sales-board/churn_rate", "sales-board/monthly"}, names(t)(c.SearchListedIn(ctx, f.drop.ID, "churn", T, 50, 0)), "within one drop")
	require.Equal(t, []string{"sales-board/monthly"}, names(t)(c.SearchListedIn(ctx, f.drop.ID, "churn", T, 1, 1)))
	require.Equal(t, []string{"sales-board/churn_rate"}, names(t)(c.SearchListed(ctx, "rate", T, 50, 0)), "an underscore in a name parts its words")
}

func TestSearchListedEmptyQuestion(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."})
	for _, q := range []string{"", "  ", "?", "!!", "nothing here", `"`, "a & | b", "churn:*"} {
		got, err := f.s.Connectors().SearchListed(ctx, q, T, 50, 0)
		require.NoError(t, err, "question %q", q)
		if q != "churn:*" {
			require.Empty(t, got, "question %q", q)
		}
	}
}

func TestDenyAndAllowListing(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."})

	denied, err := c.ListingDenied(ctx, f.drop.ID, "churn")
	require.NoError(t, err)
	require.False(t, denied)
	require.NoError(t, c.DenyListing(ctx, f.drop.ID, "churn", f.owner.ID, "wrong numbers", T))
	require.NoError(t, c.DenyListing(ctx, f.drop.ID, "churn", f.owner.ID, "still wrong", T), "a second no replaces the first")
	denied, err = c.ListingDenied(ctx, f.drop.ID, "churn")
	require.NoError(t, err)
	require.True(t, denied)

	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn, described anew."})
	require.Empty(t, names(t)(c.SearchListed(ctx, "churn", T, 50, 0)), "the no outlives a new version and a new description")

	require.NoError(t, c.AllowListing(ctx, f.drop.ID, "churn"))
	require.NoError(t, c.AllowListing(ctx, f.drop.ID, "churn"), "allowing what is not denied is no error")
	denied, err = c.ListingDenied(ctx, f.drop.ID, "churn")
	require.NoError(t, err)
	require.False(t, denied)
	require.Equal(t, []string{"sales-board/churn"}, names(t)(c.SearchListed(ctx, "churn", T, 50, 0)))
}

func TestAddStatsAsks(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."})
	row := store.QueryStat{DropID: f.drop.ID, SourceID: f.src.ID, SQLHash: "h-churn", Day: T, Asks: 2, AsksStopped: 1}
	require.NoError(t, c.AddStats(ctx, []store.QueryStat{row}))
	require.NoError(t, c.AddStats(ctx, []store.QueryStat{row}))
	page, err := c.ListApprovals(ctx, store.ApprovalListOptions{Now: T})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.EqualValues(t, 4, page.Items[0].Stats7d.Asks)
	require.EqualValues(t, 2, page.Items[0].Stats7d.AsksStopped)
	require.Zero(t, page.Items[0].Stats7d.Runs, "an ask is not a run")
}

func TestPutDeployQueriesKeepsListing(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	dep := f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."}, listing{name: "plain", unlisted: true})
	q, err := f.s.Connectors().DeployQuery(ctx, dep.ID, "churn")
	require.NoError(t, err)
	require.True(t, q.Listed)
	require.Equal(t, "Churn per month.", q.Description)
	require.Equal(t, "note of churn", q.Note)
	all, err := f.s.Connectors().DeployQueries(ctx, dep.ID)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.False(t, all[1].Listed)
}

// The admins' list says what the live version lists, and whether an admin stopped it being offered.
func TestListApprovalsCarriesTheListing(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month."}, listing{name: "quiet", description: "Not offered.", unlisted: true})
	byName := func() map[string]store.ApprovalRow {
		t.Helper()
		page, err := c.ListApprovals(ctx, store.ApprovalListOptions{Now: T})
		require.NoError(t, err)
		out := map[string]store.ApprovalRow{}
		for _, row := range page.Items {
			out[row.FirstName] = row
		}
		return out
	}
	rows := byName()
	require.Equal(t, store.Listing{Listed: true, Description: "Churn per month.", Note: "note of churn"}, rows["churn"].Listing)
	require.Equal(t, "churn", rows["churn"].Name)
	require.False(t, rows["quiet"].Listing.Listed)

	require.NoError(t, c.DenyListing(ctx, f.drop.ID, "churn", f.owner.ID, "Not for agents.", T))
	rows = byName()
	require.True(t, rows["churn"].Listing.Denied)
	require.Equal(t, "Not for agents.", rows["churn"].Listing.DeniedReason)
	require.False(t, rows["quiet"].Listing.Denied)
	denials, err := c.ListingDenials(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"churn": "Not for agents."}, denials)

	// A newer live version that no longer lists it: the old version's listing is not the drop's.
	f.liveListings(t, f.drop, listing{name: "churn", description: "Churn per month.", unlisted: true})
	rows = byName()
	require.False(t, rows["churn"].Listing.Listed, "what the live version says")
	require.True(t, rows["churn"].Listing.Denied, "a denial is the name's, and stays")

	require.NoError(t, c.AllowListing(ctx, f.drop.ID, "churn"))
	denials, err = c.ListingDenials(ctx, f.drop.ID)
	require.NoError(t, err)
	require.Empty(t, denials)
}

// One statement under two names is one approval. The admins' row shows the listed name, so its
// listing can be seen and stopped there, whichever name the file gives first.
func TestListApprovalsPrefersTheListedNameOfTwins(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	for _, names := range [][2]string{{"aaa_plain", "zzz_listed"}, {"zzz_plain", "aaa_listed"}} {
		dep := &store.Deploy{ID: newID(), DropID: f.drop.ID, Status: store.DeployReady, Source: "api", CreatedBy: f.owner.ID, CreatedAt: T}
		require.NoError(t, f.s.Deploys().Create(ctx, dep))
		row := func(name string, listed bool) store.DropQuery {
			return store.DropQuery{DeployID: dep.ID, Name: name, SourceID: f.src.ID, SQL: "SELECT 1", SQLHash: "h-twin",
				Params: json.RawMessage(`[]`), Columns: json.RawMessage(`[]`), Listed: listed, Description: "The one that is listed."}
		}
		_, err := c.EnsureApproval(ctx, &store.QueryApproval{DropID: f.drop.ID, SourceID: f.src.ID, SQLHash: "h-twin", State: store.QueryApproved, DecidedAt: T, FirstName: names[0]})
		require.NoError(t, err)
		require.NoError(t, c.PutDeployQueries(ctx, dep.ID, []store.DropQuery{row(names[0], false), row(names[1], true)}))
		f.goLive(t, f.drop, dep)
		page, err := c.ListApprovals(ctx, store.ApprovalListOptions{Now: T})
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, names[1], page.Items[0].Name)
		require.True(t, page.Items[0].Listing.Listed)
	}
}

func TestSearchListedMatchesAnyWordByItsStem(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "daily", description: "Sign-ups per day and channel."},
		listing{name: "accounts", description: "Customers per month."})
	retro := f.newDrop(t, "sprint-notes", "Team retrospective")
	f.liveListings(t, retro, listing{name: "actions", description: "Open follow-up actions."})
	find := func(q string) []string { return names(t)(c.SearchListed(ctx, q, T, 50, 0)) }

	require.Equal(t, []string{"sales-board/daily"}, find("signups"), "a hyphenated word is found written as one word")
	require.Equal(t, []string{"sales-board/daily"}, find("sign-ups"))
	require.Equal(t, []string{"sales-board/daily"}, find("channels"), "a plural finds the singular")
	require.Equal(t, []string{"sales-board/accounts"}, find("customer"), "and a singular the plural")
	require.Equal(t, []string{"sprint-notes/actions"}, find("retro"), "the start of a longer word finds it")
	require.Equal(t, []string{"sales-board/daily"}, find("sign-ups by channel last seven days"), "a word that matches nothing does not hide what the others find")
	require.Equal(t, []string{"sprint-notes/actions"}, find("retrospective follow-up actions open"))
	require.Equal(t, []string{"sales-board/daily", "sales-board/accounts"}, find("signups channel month"), "more of the question's words first")
	require.Empty(t, find("the of and"), "words too common to search by find nothing")
	require.Empty(t, find("churn"))
}

// A hyphenated word is found by each of its parts as well as written as one word, in a description
// and in a drop's title.
func TestSearchListedFindsEachPartOfAHyphenatedWord(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "leads", description: "High-quality signups, year-to-date."})
	titled := f.newDrop(t, "ops", "Real-time uptime")
	f.liveListings(t, titled, listing{name: "minutes", description: "Minutes down."})
	find := func(q string) []string { return names(t)(c.SearchListed(ctx, q, T, 50, 0)) }

	for _, q := range []string{"quality", "high", "highquality", "high-quality", "date", "year", "yeartodate"} {
		require.Equal(t, []string{"sales-board/leads"}, find(q), q)
	}
	for _, q := range []string{"time", "real", "realtime", "real-time"} {
		require.Equal(t, []string{"ops/minutes"}, find(q), q)
	}
}

// The words a question is searched by are counted after the ones too common to search by are left
// out, so a long, polite question still reaches its last word.
func TestSearchListedCountsItsWordsAfterTheCommonOnes(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	f.liveListings(t, f.drop, listing{name: "leads", description: "High-quality signups."})
	find := func(q string) []string { return names(t)(c.SearchListed(ctx, q, T, 50, 0)) }

	require.Equal(t, []string{"sales-board/leads"}, find("can you tell me how many of them there were and what we should do about signups"))
	// A question of very many words is still searched by a bounded number of them.
	var many []string
	for i := range 40 {
		many = append(many, fmt.Sprintf("word%d", i))
	}
	long := strings.Join(many, " ") + " signups"
	require.Empty(t, find(long), "the words past the limit are not searched by")
	require.LessOrEqual(t, len(listedWords(long)), maxAskedWords)
}

// A row's drop and source are read after the row, so either can be gone by then: that row is left
// out and the others are still answered.
func TestListedLeavesOutWhatWentSinceItsRowWasRead(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	trashed := f.newDrop(t, "old-board", "")
	f.liveListings(t, f.drop, listing{name: "signups", description: "Signups per month."})
	f.liveListings(t, trashed, listing{name: "leavers", description: "Leavers per month."})
	rows, err := f.s.Connectors().ListedAll(ctx, T, 50, "", "")
	require.NoError(t, err)
	require.Len(t, rows, 2)
	kept, gone := rows[1], rows[0]
	require.Equal(t, "signups", kept.Query.Name)

	// What the first read found, as it stands once the drops and the source have changed.
	require.NoError(t, f.s.Drops().SoftDelete(ctx, trashed.ID, store.ReasonDeleted, T))
	noSource := kept
	noSource.Query.SourceID = newID()
	c, isRepo := f.s.Connectors().(*connectors)
	require.True(t, isRepo)
	got, err := c.withDropAndSource(ctx, []store.ListedQuery{gone, kept, kept, noSource}, []string{trashed.ID, newID(), f.drop.ID, f.drop.ID})
	require.NoError(t, err, "a drop or a source that is gone fails nothing")
	require.Len(t, got, 1, "a drop in the trash, a drop that is gone and a source that is gone are each left out")
	require.Equal(t, "signups", got[0].Query.Name)
	require.Equal(t, f.drop.ID, got[0].Drop.ID)
	require.Equal(t, f.src.ID, got[0].Source.ID)
}

// A drop's title is searched as a description is. The description's reading is written out in the
// migration and the title's in Go, so the two are held to the same words here.
func TestListedTitleIsReadAsADescriptionIs(t *testing.T) {
	sqlText, err := migrationFS.ReadFile("migrations/0002_listed_queries.sql")
	require.NoError(t, err)
	for _, reading := range []string{wordsAsWritten("description"), hyphensClosed("description")} {
		require.Contains(t, string(sqlText), "setweight("+reading+", 'A')")
	}
	require.Equal(t, "("+wordsAsWritten(dropTitle)+" || "+hyphensClosed(dropTitle)+")", listedTitle)
}

// The admins' list is narrowed by part of a drop's slug, so it follows a slug as it is typed.
func TestListApprovalsByPartOfADropsSlug(t *testing.T) {
	f := newConnectorFixture(t, open)
	ctx := context.Background()
	c := f.s.Connectors()
	other, trashed := f.newDrop(t, "sales-archive", ""), f.newDrop(t, "sales-old", "")
	f.liveListings(t, f.drop, listing{name: "signups", description: "Signups per month."})
	f.liveListings(t, other, listing{name: "leavers", description: "Leavers per month."})
	f.liveListings(t, trashed, listing{name: "gone", description: "Gone."})
	require.NoError(t, f.s.Drops().SoftDelete(ctx, trashed.ID, store.ReasonDeleted, T))

	slugs := func(has string) []string {
		page, err := c.ListApprovals(ctx, store.ApprovalListOptions{DropSlugHas: has})
		require.NoError(t, err)
		out := []string{}
		for _, row := range page.Items {
			out = append(out, row.DropSlug)
		}
		return out
	}
	require.ElementsMatch(t, []string{"sales-board", "sales-archive"}, slugs("sales"), "every drop whose slug has the text, and none in the trash")
	require.Equal(t, []string{"sales-board"}, slugs("s-bo"), "the text may be anywhere in the slug")
	require.Equal(t, []string{"sales-board"}, slugs("sales-board"))
	require.Empty(t, slugs("nothing-has-this"), "text no drop has lists nothing")
	require.Empty(t, slugs("%"), "the text is matched as it is, never as a pattern")
}
