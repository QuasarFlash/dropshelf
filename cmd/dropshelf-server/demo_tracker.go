package main

import (
	"context"
	"net/http"
	"sort"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The demo tracker is the second thing demo mcp-server serves: a small issue tracker at
// /tracker/mcp that asks nobody to sign in. demo install registers it as the source demo-tracker
// with auth none, and the demo-issues drop calls its tools, so a fresh stack shows a drop reading
// an MCP server without anyone connecting first. Its issues are fixed, so the page and its tests
// know what they will see. The token endpoint at /mcp is the one for trying sign-in.

const trackerPath = "/tracker/mcp"

// trackerIssue is one issue the tracker knows.
type trackerIssue struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Team     string `json:"team"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
	Assignee string `json:"assignee"`
	Updated  string `json:"updated"`
}

var trackerIssues = []trackerIssue{
	{"SHELF-142", "Dark mode flashes white on first load", "web", "high", "open", "Emily", "2026-11-20"},
	{"SHELF-141", "Upload progress stalls at 99% on large zips", "server", "high", "in_progress", "Arman", "2026-11-21"},
	{"SHELF-139", "Explain retention in the publish dialog", "docs", "medium", "open", "Sam", "2026-11-19"},
	{"SHELF-138", "Drop list sorts by name instead of last update", "web", "medium", "in_progress", "Emily", "2026-11-20"},
	{"SHELF-137", "Rate limit answers without Retry-After", "server", "medium", "open", "Mike", "2026-11-18"},
	{"SHELF-135", "Copy link button needs a confirmation", "web", "low", "open", "Mahshid", "2026-11-17"},
	{"SHELF-134", "Postgres pool waits too long under load", "server", "high", "open", "Arman", "2026-11-21"},
	{"SHELF-133", "Self-host guide skips the Dex redirect URI", "docs", "high", "in_progress", "Sam", "2026-11-21"},
	{"SHELF-131", "Comment pins drift on narrow screens", "web", "medium", "closed", "Mahshid", "2026-11-16"},
	{"SHELF-130", "Version host serves stale 404 page", "server", "low", "closed", "Mike", "2026-11-15"},
	{"SHELF-128", "CLI completion misses publish flags", "docs", "low", "closed", "Sam", "2026-11-15"},
	{"SHELF-127", "Thumbnail capture times out on heavy pages", "server", "medium", "closed", "Arman", "2026-11-14"},
	{"SHELF-125", "Keyboard focus lost after closing the share menu", "web", "medium", "closed", "Emily", "2026-11-13"},
}

type listIssuesIn struct {
	Status string `json:"status,omitempty" jsonschema:"open, in_progress, closed, or all; all when left out"`
	Team   string `json:"team,omitempty" jsonschema:"web, server, docs, or all; all when left out"`
}

type listIssuesOut struct {
	Issues []trackerIssue `json:"issues"`
}

// teamCount is one team's issues by status, as the overall counts are. Active is open and in
// progress together, the work not yet done.
type teamCount struct {
	Team       string `json:"team"`
	Open       int    `json:"open"`
	InProgress int    `json:"inProgress"`
	Closed     int    `json:"closed"`
	Active     int    `json:"active" jsonschema:"open and in progress together"`
	Total      int    `json:"total"`
}

type summaryOut struct {
	Open       int         `json:"open"`
	InProgress int         `json:"inProgress"`
	Closed     int         `json:"closed"`
	HighOpen   int         `json:"highOpen"`
	Teams      []teamCount `json:"teams"`
}

func listIssues(in listIssuesIn) listIssuesOut {
	out := listIssuesOut{Issues: []trackerIssue{}}
	for _, is := range trackerIssues {
		if in.Status != "" && in.Status != "all" && is.Status != in.Status {
			continue
		}
		if in.Team != "" && in.Team != "all" && is.Team != in.Team {
			continue
		}
		out.Issues = append(out.Issues, is)
	}
	return out
}

func issueSummary() summaryOut {
	var s summaryOut
	teams := map[string]*teamCount{}
	for _, is := range trackerIssues {
		t := teams[is.Team]
		if t == nil {
			t = &teamCount{Team: is.Team}
			teams[is.Team] = t
		}
		t.Total++
		switch is.Status {
		case "open":
			s.Open++
			t.Open++
			t.Active++
			if is.Priority == "high" {
				s.HighOpen++
			}
		case "in_progress":
			s.InProgress++
			t.InProgress++
			t.Active++
		case "closed":
			s.Closed++
			t.Closed++
		}
	}
	for _, t := range teams {
		s.Teams = append(s.Teams, *t)
	}
	// Most active work first, then by name, so the answer is the same on every call.
	sort.Slice(s.Teams, func(i, j int) bool {
		if s.Teams[i].Active != s.Teams[j].Active {
			return s.Teams[i].Active > s.Teams[j].Active
		}
		return s.Teams[i].Team < s.Teams[j].Team
	})
	return s
}

// trackerHandler serves the tracker's MCP endpoint. It keeps no session and checks no token.
func trackerHandler() http.Handler {
	srv := mcp.NewServer(&mcp.Implementation{Name: "dropshelf-demo-tracker", Version: "1"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(srv, &mcp.Tool{Name: "list_issues", Description: "Issues in the demo tracker, filtered by status and team.", Annotations: readOnly},
		func(_ context.Context, _ *mcp.CallToolRequest, in listIssuesIn) (*mcp.CallToolResult, listIssuesOut, error) {
			return nil, listIssues(in), nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "issue_summary", Description: "How many issues are open, in progress and closed, overall and per team, and how many open issues are high priority. A team's active is its open and in progress together.", Annotations: readOnly},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, summaryOut, error) {
			return nil, issueSummary(), nil
		})
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
}
