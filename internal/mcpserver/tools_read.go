package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dropshelf/dropshelf/internal/api"
)

type listDropsIn struct {
	All    bool   `json:"all,omitempty" jsonschema:"every drop you may see, not only your own"`
	Query  string `json:"query,omitempty" jsonschema:"a substring of the name"`
	Type   string `json:"type,omitempty" jsonschema:"only drops of this type (site); all drops when omitted"`
	Limit  int    `json:"limit,omitempty" jsonschema:"page size, 1 to 200; 50 when omitted"`
	Cursor string `json:"cursor,omitempty" jsonschema:"the nextCursor of the previous page, for the page after it"`
}

type slugIn struct {
	Slug string `json:"slug" jsonschema:"the drop's name, the first label of its address"`
}

func dropPath(slugName string) string { return "/api/v1/drops/" + url.PathEscape(slugName) }

func (s *server) listDropsTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "list_drops", Description: "The caller's own drops, newest update first, one page at a time. With all, every drop the caller may see: their own, the public ones and the restricted ones they were added to, and for an admin every drop. A page with more after it carries nextCursor; pass it back as cursor for the next.",
		Annotations: readOnly, OutputSchema: s.dropPage}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in listDropsIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{}
		if in.All {
			q.Set("all", "true")
		}
		if in.Query != "" {
			q.Set("q", in.Query)
		}
		if in.Type != "" {
			q.Set("type", in.Type)
		}
		// The API checks the range and the cursor, and its 400 is the tool error.
		if in.Limit != 0 {
			q.Set("limit", strconv.Itoa(in.Limit))
		}
		if in.Cursor != "" {
			q.Set("cursor", in.Cursor)
		}
		page, fail, err := s.getJSON(ctx, outer(req.Extra), tok, "/api/v1/drops?"+q.Encode())
		if err != nil || fail != nil {
			return fail, nil, err
		}
		items, _ := page["items"].([]any)
		summary := fmt.Sprintf("%d drops", len(items))
		if next, _ := page["nextCursor"].(string); next != "" {
			summary += "; more with cursor " + next
		}
		return ok(summary, page), page, nil
	})
}

func (s *server) getDropTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "get_drop", Description: "One drop: its address, owner, visibility, retention, expiry and current version, and for its owner and editors the live version's queries with their state.",
		Annotations: readOnly, OutputSchema: s.dropRead}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		hdr := outer(req.Extra)
		drop, fail, err := s.dropFor(ctx, hdr, tok, in.Slug)
		if err != nil || fail != nil {
			return fail, nil, err
		}
		note := ""
		if s.cfg.Instance.Platform.Connectors.Enabled {
			// A viewer's 404 here is not the drop's absence: they see the drop and not its queries.
			if qs, fail, err := s.getJSON(ctx, hdr, tok, dropPath(in.Slug)+"/queries"); err == nil && fail == nil {
				if items, _ := qs["queries"].([]any); len(items) > 0 {
					drop["queries"] = items
					note = queriesNote(items)
				}
			}
		}
		return ok(fmt.Sprintf("%s at %s", in.Slug, drop["url"])+note+unresolvedNote(drop), drop), drop, nil
	})
}

// dropFor reads one drop, with the 404 answered as "no such drop: <slug>".
func (s *server) dropFor(ctx context.Context, hdr http.Header, tok, slugName string) (map[string]any, *mcp.CallToolResult, error) {
	return s.readJSON(ctx, hdr, tok, dropPath(slugName), slugName)
}

func (s *server) listVersionsTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "list_versions", Description: "Every version of a drop, newest first, with its status, whether it is live, and its preview address when it can be looked at.",
		Annotations: readOnly}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		page, fail, err := s.readJSON(ctx, outer(req.Extra), tok, dropPath(in.Slug)+"/deploys", in.Slug)
		if err != nil || fail != nil {
			return fail, nil, err
		}
		items, _ := page["items"].([]any)
		return ok(fmt.Sprintf("%d versions of %s", len(items), in.Slug), page), page, nil
	})
}

type platformGuideIn struct {
	Section string `json:"section,omitempty" jsonschema:"one section of the full guide by its heading or a word of it (visitor, store, outside, sync, uploaded, company, documents, routes, rules, tokens), or all for the whole guide; the short start when omitted"`
}

// guideSection is one "## " section of the platform guide: its heading and its text, heading included.
type guideSection struct{ heading, text string }

// guideSections splits the rendered platform guide at its "## " headings. The text before the first
// heading is the guide's start, which holds this instance's switches and limits.
func guideSections(guide string) (start string, sections []guideSection) {
	parts := strings.Split("\n"+guide, "\n## ")
	start = strings.TrimSpace(parts[0])
	for _, p := range parts[1:] {
		heading, _, _ := strings.Cut(p, "\n")
		sections = append(sections, guideSection{heading: strings.TrimSpace(heading), text: "## " + strings.TrimRight(p, "\n") + "\n"})
	}
	return start, sections
}

// instanceParagraph is the paragraph api.RenderPlatformGuide wrote into the guide's start: what this
// instance has switched on, and its limits. Empty when the guide has none.
func instanceParagraph(start string) string {
	for _, para := range strings.Split(start, "\n\n") {
		if strings.HasPrefix(para, "This instance ") {
			return strings.Join(strings.Fields(para), " ")
		}
	}
	return ""
}

// sectionCloser ends every section answer of get_platform_guide.
const sectionCloser = "\nThe short start, get_platform_guide with no section, has the patterns and the rules that bite.\n"

// platformGuideTool answers the short start by default and the full reference on request. It used
// to answer the whole guide, about 27,000 characters, and every agent of MCP loop run one paid for
// it on every call, some twice, while the short start it pointed to was a skill resource their host
// could not read. A document an agent is told to read first is the one it reads, so the first answer
// is the short one, and it names the sections of the long one.
//
// It declares no output schema on purpose: a host shows the model a tool's structured content in
// place of its text when there is both, and when this tool answered the instance's limits as
// structured content, Claude Code passed the model those limits and never the guide.
func (s *server) platformGuideTool(srv *mcp.Server) {
	guide := string(s.cfg.PlatformGuide)
	start, sections := guideSections(guide)
	headings := make([]string, len(sections))
	for i, sec := range sections {
		headings[i] = sec.heading
	}
	names := strings.Join(headings, "; ")
	t := &mcp.Tool{Name: "get_platform_guide", Description: "How a drop's page on this instance knows who its visitor is, stores and syncs documents, takes uploads and reads company data. Call it before building a drop that uses /_dropshelf/ APIs. With no argument it answers the short start: this instance's switches and limits, five patterns with code and the rules that bite, which is enough for most pages. section answers one section of the full reference, and section all the whole of it, the dropshelf://docs/platform resource.",
		Annotations: readOnly}
	mcp.AddTool(srv, t, func(_ context.Context, _ *mcp.CallToolRequest, in platformGuideIn) (*mcp.CallToolResult, any, error) {
		base := strings.TrimSuffix(s.cfg.PublicBaseURL, "/")
		want := strings.ToLower(strings.TrimSpace(in.Section))
		switch want {
		case "":
			// The pointer comes first for a host that drops embedded resources, so the model still
			// learns where the text is. Claude Code passes the resource's text on, which is checked live.
			text := "The short start of the platform guide follows as the resource " + skillStartURI + ". If it is not shown, GET " + base + "/docs/platform-patterns.mcp.md."
			if para := instanceParagraph(start); para != "" {
				text += " " + para
			}
			text += " For more than the patterns, call get_platform_guide again with section set to one of: " + names + "; or all for the whole reference."
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text},
				&mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: skillStartURI, MIMEType: "text/markdown", Text: string(api.PlatformPatternsMCP())}}}}, nil, nil
		case "all", "full":
			pointer := &mcp.TextContent{Text: "The whole platform guide follows as the resource " + platformGuideURI + ". If it is not shown, read that resource, or GET " + base + "/docs/platform.md."}
			return &mcp.CallToolResult{Content: []mcp.Content{pointer, &mcp.EmbeddedResource{Resource: s.platformGuide()}}}, nil, nil
		}
		var found []guideSection
		for _, sec := range sections {
			h := strings.ToLower(sec.heading)
			if h == want {
				found = []guideSection{sec}
				break
			}
			if strings.Contains(h, want) {
				found = append(found, sec)
			}
		}
		if len(found) != 1 {
			problem := "no section of the platform guide matches " + strconv.Quote(in.Section)
			if len(found) > 1 {
				problem = strconv.Quote(in.Section) + " matches more than one section of the platform guide"
			}
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: problem + ". The sections are: " + names + ". Give one, or all for the whole guide."}}}, nil, nil
		}
		// Plain text, since a section is no resource of its own. The instance's switches and limits
		// travel with the short start only: every agent of MCP loop run three read it first, and then
		// paid for the same paragraph again in each of its section calls.
		// The closing line is for an agent that asks for a section first: fixer C of MCP loop run four
		// read only "store", never met the rules, and fetched all of dropshelf.js to learn an error's shape.
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: found[0].text + sectionCloser}}}, nil, nil
	})
}
