package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/oklog/ulid/v2"
	"github.com/stretchr/testify/require"

	srvconfig "github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/migrate"
	"github.com/dropshelf/dropshelf/internal/store"
)

// A whole migration, as an agent runs it, of a page two people voted on.
func TestMigrateBookClubEndToEnd(t *testing.T) {
	s := newRealServer(t)
	bob := s.bob()
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "bookclub")
	votes, err := os.ReadFile(filepath.Join(dir, "data", "votes.jsonl"))
	require.NoError(t, err)
	write(t, dir, map[string]string{
		"data/votes.jsonl": string(votes) + `{"id":"` + boThere + `","data":{"book":"hunger","at":1797375700000}}` + "\n",
		"people.json":      `{` + adaIs + `,"` + boThere + `":{"email":"bob@example.com","name":"Bo"}}`,
	})
	decided(t, e)
	require.Empty(t, stateOf(t, dir).Open())

	write(t, dir, map[string]string{"drop/index.html": convertedClub(t)})
	home := e.dir
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("push", "--draft", "--type", "site", "--slug", "club", "--visibility", "restricted"), e.err.String())
	require.Equal(t, ExitOK, e.run("share", "bob@example.com"), e.err.String())
	e.dir = home
	data(t, e)
	require.Contains(t, passes(t, e), "dropshelf publish")

	st := stateOf(t, dir)
	ada, bo := st.IDs[adaThere], st.IDs[boThere]
	require.Equal(t, meID(t, e), ada)
	require.Len(t, stored(t, e, "books"), 4)
	got := stored(t, e, "votes")
	require.Len(t, got, 2)
	require.Equal(t, bo, got[bo]["createdBy"])
	require.Equal(t, ada, got[ada]["createdBy"])

	// Nobody sees it until its owner publishes it.
	live := func() any {
		code, body := s.do(s.alice(), http.MethodGet, s.URL+"/api/v1/drops/club", "", nil)
		require.Equal(t, http.StatusOK, code, string(body))
		var d map[string]any
		require.NoError(t, json.Unmarshal(body, &d))
		return d["currentDeploy"]
	}
	require.Nil(t, live())
	e.dir = filepath.Join(dir, "drop")
	require.Equal(t, ExitOK, e.run("publish"), e.err.String())
	e.dir = home
	require.NotNil(t, live())
	require.Contains(t, s.page(bob, "club", "/"), "Book club picks")

	// Each person's vote is theirs: they change their own, and nobody else's.
	vote := s.dropURL("club") + "/_dropshelf/db/votes/"
	own := []string{"Origin", s.dropURL("club"), "X-Dropshelf-Client", "test"}
	code, body := s.do(bob, http.MethodDelete, vote+ada, "", nil, own...)
	require.Equal(t, http.StatusForbidden, code, string(body))
	code, body = s.do(bob, http.MethodDelete, vote+bo, "", nil, own...)
	require.Less(t, code, 300, string(body))
	require.Len(t, stored(t, e, "votes"), 1)

	// Running it again brings no vote back.
	require.Contains(t, data(t, e), "moved before")
	require.Len(t, stored(t, e, "votes"), 1)
}

// trackerSource is a real MCP server with the issue desk's two tools, as a source of the instance.
func trackerSource(t *testing.T, s *realServer) {
	t.Helper()
	type in struct {
		Status string `json:"status,omitempty"`
		Team   string `json:"team,omitempty"`
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "tracker", Version: "1"}, nil)
	reads := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(srv, &mcp.Tool{Name: "issue_summary", Annotations: reads}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, map[string]any, error) {
		return nil, map[string]any{"open": 2, "inProgress": 1, "closed": 0, "highOpen": 1}, nil
	})
	mcp.AddTool(srv, &mcp.Tool{Name: "list_issues", Annotations: reads}, func(_ context.Context, _ *mcp.CallToolRequest, i in) (*mcp.CallToolResult, map[string]any, error) {
		return nil, map[string]any{"issues": []map[string]any{{"id": "A-1", "title": "Asked for " + i.Status + " of " + i.Team}}}, nil
	})
	hs := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true}))
	t.Cleanup(hs.Close)
	cfg, err := json.Marshal(mcpkind.Config{URL: hs.URL, Auth: mcpkind.AuthNone, Tools: []string{"issue_summary", "list_issues"}})
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, s.st.Connectors().CreateSource(context.Background(), &store.ConnectorSource{ID: ulid.Make().String(), Name: "demo-tracker",
		Kind: "mcp", Driver: mcpkind.Driver, Config: cfg, CacheDefault: 15 * time.Minute, CacheMin: time.Second, Timeout: 10 * time.Second,
		MaxRows: 1, MaxConcurrent: 2, MaxBytes: 1 << 20, CreatedAt: now, UpdatedAt: now}))
}

// A page on company data: its connector is found among the instance's sources, and its queries answer.
func TestMigrateIssueDeskEndToEnd(t *testing.T) {
	s := newRealServer(t, func(c *srvconfig.Config) {
		c.Connectors.Enabled = true
		c.Connectors.Secrets = []string{"0123456789abcdef0123456789abcdef"}
		c.Connectors.MCP.AllowHTTP = true
	})
	trackerSource(t, s)
	e := newTEnv(t)
	s.signIn(e, s.alice())
	dir := exported(t, e, "issuedesk")
	decided(t, e)
	c := stateOf(t, dir).Connectors[0]
	require.Equal(t, []any{migrate.ConnectorMatched, "demo-tracker"}, []any{c.State, c.Source})

	page, err := os.ReadFile("../migrate/testdata/converted/issuedesk.html")
	require.NoError(t, err)
	write(t, dir, map[string]string{"drop/index.html": string(page)})
	pushDraft(t, e, dir, "desk")
	got, said := failures(t, e)
	require.Len(t, got.Failures, 2, said)
	require.Contains(t, said, "no query calls list_issues on demo-tracker")

	write(t, dir, map[string]string{"drop/_dropshelf/queries.yaml": `queries:
  issue_summary:
    source: demo-tracker
    tool: issue_summary
  list_issues:
    source: demo-tracker
    tool: list_issues
    args:
      status: "{{status}}"
      team: "{{team}}"
    params:
      status: { type: enum, values: [open, in_progress, closed, all], default: open }
      team: { type: enum, values: [all, web, server, docs], default: all }
`})
	pushDraft(t, e, dir, "desk")
	data(t, e)
	passes(t, e)
	require.Equal(t, ExitOK, e.run("fetch", "/_dropshelf/connect/demo-tracker/list_issues?status=closed", "-d", "desk", "--version", "2"), e.err.String())
	require.Contains(t, e.out.String(), "Asked for closed of all")
}
