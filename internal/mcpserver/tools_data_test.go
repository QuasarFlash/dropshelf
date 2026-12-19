package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dropshelf/dropshelf/internal/store"
)

// An agent's whole migration over MCP: read, change, dry-run, import, delete one, wipe.
func TestDataToolsMigrateACollection(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	ctx := context.Background()
	drop, err := h.st.Drops().GetBySlug(ctx, "poll")
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
	for i := range 3 {
		_, err := h.st.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "votes", ID: fmt.Sprintf("v%d", i), Data: []byte(fmt.Sprintf(`{"place":"p%d"}`, i)),
			CreatedBy: "ALICE", UpdatedBy: "ALICE", CreatedAt: h.now, UpdatedAt: h.now}, store.Actor{UserID: "ALICE"}, lim)
		require.NoError(t, err)
	}
	alice := h.session(t, "alice")

	res := call(t, alice, "list_collections", map[string]any{"slug": "poll"})
	require.False(t, res.IsError, text(res))
	require.Contains(t, text(res), "1 collection")

	res = call(t, alice, "list_documents", map[string]any{"slug": "poll", "collection": "votes", "limit": 2})
	require.False(t, res.IsError, text(res))
	page := res.StructuredContent.(map[string]any)
	require.Len(t, page["items"], 2)
	require.NotEmpty(t, page["nextCursor"])

	res = call(t, alice, "list_documents", map[string]any{"slug": "poll", "collection": "votes", "limit": 200})
	docs := res.StructuredContent.(map[string]any)["items"].([]any)
	for _, d := range docs {
		m := d.(map[string]any)
		m["place"] = strings.ToUpper(m["place"].(string))
	}
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": docs, "dryRun": true})
	require.False(t, res.IsError, text(res))
	require.EqualValues(t, 3, res.StructuredContent.(map[string]any)["replaced"])
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": docs})
	require.False(t, res.IsError, text(res))
	got, err := h.st.Docs().Get(ctx, drop.ID, "votes", "v0")
	require.NoError(t, err)
	require.JSONEq(t, `{"place":"P0"}`, string(got.Data))

	// The same documents again: their revs moved, so it is a conflict the agent can read.
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": []any{map[string]any{"id": "v1", "rev": 1, "place": "again"}}})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "changed since")
	require.NotEmpty(t, res.StructuredContent.(map[string]any)["conflicts"])

	res = call(t, alice, "delete_documents", map[string]any{"slug": "poll", "collection": "votes", "ids": []string{"v2", "nope"}})
	require.False(t, res.IsError, text(res))
	require.EqualValues(t, 1, res.StructuredContent.(map[string]any)["deleted"])

	res = call(t, alice, "wipe_collection", map[string]any{"slug": "poll", "collection": "votes"})
	require.False(t, res.IsError, text(res))
	u, err := h.st.Docs().Usage(ctx, drop.ID)
	require.NoError(t, err)
	require.Zero(t, u.Docs)

	res = call(t, h.session(t, "bob"), "list_documents", map[string]any{"slug": "poll", "collection": "votes"})
	require.True(t, res.IsError, "bob may not edit alice's drop")
}

func TestImportCollectionCapsItsInput(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	alice := h.session(t, "alice")
	many := make([]any, 1001)
	for i := range many {
		many[i] = map[string]any{"id": fmt.Sprintf("d%d", i), "n": i}
	}
	res := call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": many})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "at most 1000 documents")
	big := []any{map[string]any{"id": "big", "s": strings.Repeat("x", 1<<20)}}
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": big})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "1 MB")
}

// A document without an id would be created again by every retry, so the tool asks for ids and its
// idempotent annotation stays true.
func TestImportCollectionNeedsIDs(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	res := call(t, h.session(t, "alice"), "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": []any{map[string]any{"place": "x"}}})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "document 1 has no id")
	require.Contains(t, text(res), "starting with a letter or digit")
}

func TestDataToolsReportWhatTheAPIRefuses(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	ctx := context.Background()
	drop, err := h.st.Drops().GetBySlug(ctx, "poll")
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
	_, err = h.st.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "votes", ID: "v", Data: []byte(`{"n":1}`),
		CreatedBy: "ALICE", UpdatedBy: "ALICE", CreatedAt: h.now, UpdatedAt: h.now}, store.Actor{UserID: "ALICE"}, lim)
	require.NoError(t, err)
	alice := h.session(t, "alice")

	// An unknown drop is named as one, on a collection route too.
	res := call(t, alice, "wipe_collection", map[string]any{"slug": "nope", "collection": "votes"})
	require.True(t, res.IsError)
	require.Equal(t, "no such drop: nope", text(res))

	// An invalid line comes back as a tool error that names it.
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": []any{map[string]any{"id": "_bad"}}})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "documents[0]")
	require.NotEmpty(t, res.StructuredContent.(map[string]any)["errors"])

	// The 1 MB cap counts the documents as sent: 750 KB of < would be 4.5 MB HTML-escaped. Each
	// document stays under the harness's 64 KB per-document cap, so the dry run passes outright.
	var html []any
	for i := range 15 {
		html = append(html, map[string]any{"id": fmt.Sprintf("h%d", i), "s": strings.Repeat("<", 50<<10)})
	}
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": html, "dryRun": true})
	require.False(t, res.IsError, text(res))
	require.EqualValues(t, 15, res.StructuredContent.(map[string]any)["created"])
}

// The rev checks and force reach the API through both writing tools.
func TestDataToolsCarryRevAndForce(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	ctx := context.Background()
	drop, err := h.st.Drops().GetBySlug(ctx, "poll")
	require.NoError(t, err)
	lim := store.DocLimits{MaxCollectionsPerDrop: 50, MaxDocsPerDrop: 100, MaxBytesPerDrop: 1 << 20, MaxDocBytes: 1 << 16}
	for _, id := range []string{"a", "b"} {
		_, err := h.st.Docs().Create(ctx, &store.Doc{DropID: drop.ID, Collection: "votes", ID: id, Data: []byte(`{"n":1}`),
			CreatedBy: "ALICE", UpdatedBy: "ALICE", CreatedAt: h.now, UpdatedAt: h.now}, store.Actor{UserID: "ALICE"}, lim)
		require.NoError(t, err)
	}
	alice := h.session(t, "alice")
	stale := []any{map[string]any{"id": "a", "rev": 999999, "n": 2}}

	res := call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": stale})
	require.True(t, res.IsError, "a stale rev is a conflict")
	res = call(t, alice, "import_collection", map[string]any{"slug": "poll", "collection": "votes", "documents": stale, "force": true})
	require.False(t, res.IsError, text(res))
	require.EqualValues(t, 1, res.StructuredContent.(map[string]any)["replaced"])

	res = call(t, alice, "delete_documents", map[string]any{"slug": "poll", "collection": "votes", "documents": []any{map[string]any{"id": "b", "rev": 999999}}})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "nothing was deleted")
	require.NotEmpty(t, res.StructuredContent.(map[string]any)["conflicts"])
	res = call(t, alice, "delete_documents", map[string]any{"slug": "poll", "collection": "votes", "documents": []any{map[string]any{"id": "b", "rev": 999999}}, "force": true})
	require.False(t, res.IsError, text(res))
	require.EqualValues(t, 1, res.StructuredContent.(map[string]any)["deleted"])
}

// TestShareCollectionSetsWhoMayChangeIt: the rule a page cannot set for itself is a tool, so a drop
// every visitor edits can be built over MCP alone (MCP loop run one, 2026-11-24).
func TestShareCollectionSetsWhoMayChangeIt(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "board", map[string]string{"index.html": "a"})
	alice := h.session(t, "alice")
	shared := func() map[string]bool {
		res := call(t, alice, "list_collections", map[string]any{"slug": "board"})
		require.False(t, res.IsError, text(res))
		out := map[string]bool{}
		for _, c := range res.StructuredContent.(map[string]any)["collections"].([]any) {
			m := c.(map[string]any)
			out[m["name"].(string)], _ = m["shared"].(bool)
		}
		return out
	}

	res := call(t, alice, "share_collection", map[string]any{"slug": "board", "collection": "items"})
	require.False(t, res.IsError, text(res))
	require.Equal(t, "board/items is shared", text(res))
	require.Equal(t, map[string]any{"collection": "items", "shared": true}, res.StructuredContent)
	require.True(t, shared()["items"], "shared before it holds a document, and list_collections shows it")

	res = call(t, alice, "share_collection", map[string]any{"slug": "board", "collection": "items"})
	require.False(t, res.IsError, "sharing twice changes nothing")
	res = call(t, alice, "share_collection", map[string]any{"slug": "board", "collection": "items", "unshare": true})
	require.False(t, res.IsError, text(res))
	require.Equal(t, "board/items is no longer shared", text(res))
	require.False(t, shared()["items"])

	bob := h.session(t, "bob")
	res = call(t, bob, "share_collection", map[string]any{"slug": "board", "collection": "items"})
	require.True(t, res.IsError, "a visitor cannot open a collection up")
	res = call(t, alice, "share_collection", map[string]any{"slug": "nope", "collection": "items"})
	require.True(t, res.IsError)
	// A drop that is not made yet is the usual reason, and the answer gives the order that works
	// (MCP loop run two: a builder shared first, as the description said, and got this twice).
	require.Equal(t, "no such drop: nope. A new drop has to exist before a collection of it is shared: make it, which is a draft (create_upload or write_drop_files), call share_collection, then publish_version", text(res))
	require.Equal(t, "no such drop", res.StructuredContent.(map[string]any)["title"])
}

// TestANewDropCanStartAsADraft: write_drop_files makes a new drop whose first version is a draft
// unless publish is true, so a collection can be shared before any visitor opens the page, without a
// shell (MCP loop run two).
func TestANewDropCanStartAsADraft(t *testing.T) {
	h := newHarnessDB(t)
	alice := h.session(t, "alice")
	res := call(t, alice, "write_drop_files", map[string]any{"slug": "list", "type": "site", "note": "First version",
		"files": []map[string]any{{"path": "index.html", "content": "<h1>list</h1>"}}})
	require.False(t, res.IsError, text(res))
	res = call(t, alice, "get_drop", map[string]any{"slug": "list"})
	require.False(t, res.IsError, text(res))
	require.Nil(t, res.StructuredContent.(map[string]any)["currentDeploy"], "nothing is live yet")
	res = call(t, alice, "share_collection", map[string]any{"slug": "list", "collection": "items"})
	require.False(t, res.IsError, text(res))
	res = call(t, alice, "publish_version", map[string]any{"slug": "list", "version": 1})
	require.False(t, res.IsError, text(res))
	require.NotNil(t, res.StructuredContent.(map[string]any)["currentDeploy"])
}

// A member who may open a drop but not edit it is refused the owner's reading tools, and the
// refusal names the tool that reads what the drop's pages read.
func TestOwnerOnlyDataReadsPointAtFetchFromDrop(t *testing.T) {
	h := newHarnessDB(t)
	h.seed(t, "alice", "poll", map[string]string{"index.html": "x"})
	bob := h.session(t, "bob")

	res := call(t, bob, "list_documents", map[string]any{"slug": "poll", "collection": "votes"})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "Only the owner, an editor or an admin")
	require.Contains(t, text(res), "fetch_from_drop with path /_dropshelf/db/votes reads what its pages read")

	res = call(t, bob, "list_collections", map[string]any{"slug": "poll"})
	require.True(t, res.IsError)
	require.Contains(t, text(res), "fetch_from_drop with path /_dropshelf/db/<collection> reads what its pages read")

	// A drop that is not there is still only that.
	res = call(t, bob, "list_documents", map[string]any{"slug": "nope", "collection": "votes"})
	require.Equal(t, "no such drop: nope", text(res))
}
