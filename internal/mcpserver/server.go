package mcpserver

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dropshelf/dropshelf/internal/api"
)

// Config is what the wiring hands New.
type Config struct {
	API http.Handler // the API as mounted, authentication middleware included
	// Drops is the drop hosts' handler, visitor authentication included, which fetch_from_drop sends
	// its request to. Nil serves no such tool.
	Drops         http.Handler
	PublicBaseURL string
	Version       string
	AgentsGuide   []byte           // served as the dropshelf://docs/agents resource
	PlatformGuide []byte           // the platform guide rendered for this instance (api.RenderPlatformGuide), served by the tool, the resource and the skill
	Instance      api.InstanceRepr // GET /api/v1/instance's representation, served as dropshelf://instance
	Log           *slog.Logger     // where a panic in the in-process API call is logged; nil is slog.Default
	// BrowserLinkTTL and BrowserLinkSessionTTL are how long an unopened browser link and the session it
	// opens last (auth.browserLinks). get_browser_link is listed, and says them, when the first is set.
	BrowserLinkTTL        time.Duration
	BrowserLinkSessionTTL time.Duration
}

type server struct {
	c *client
	// drops is c for the drop hosts' handler; only its serve is used.
	drops    *client
	cfg      Config
	drop     map[string]any // the Drop schema, inlined and portable
	dropPage map[string]any // { items: [Drop], nextCursor }
	// dropRead is get_drop's answer: the Drop schema, with its live version's queries where the
	// caller manages the drop and connectors are on.
	dropRead map[string]any
}

// New builds the SDK server with every tool and resource and returns the Streamable HTTP handler.
// Stateless: each request carries its own token and is validated by the API on every call, so a
// replica keeps no session table, a rollout loses nothing, and the SDK offers the 2026-07-28
// protocol; older clients negotiate down on their own.
func New(cfg Config) http.Handler { return wrap(newServer(cfg)) }

// newServer builds the SDK server with every tool, resource and skill registered. New serves it over
// Streamable HTTP; Describe lists it in process.
func newServer(cfg Config) *mcp.Server {
	// The API's Drop schema, with its type unions spelled as anyOf, since every tool that answers a
	// drop declares it and a client that takes one type per schema has to be able to read it.
	s := &server{c: newClient(cfg.API, cfg.PublicBaseURL, cfg.Version, cfg.Log), cfg: cfg, drop: portable(api.ResolvedSchema("Drop"))}
	if cfg.Drops != nil {
		s.drops = newClient(cfg.Drops, cfg.PublicBaseURL, cfg.Version, cfg.Log)
	}
	s.dropRead = s.drop
	if cfg.Instance.Platform.Connectors.Enabled {
		s.dropRead = withQueries(s.drop, portable(api.ResolvedSchema("DropQuery")), "the live version's queries from _dropshelf/queries.yaml with their state, for the drop's owner, editors and admins")
	}
	s.dropPage = map[string]any{"type": "object", "required": []any{"items"},
		"properties": map[string]any{"items": map[string]any{"type": "array", "items": s.drop}, "nextCursor": map[string]any{"type": "string"}}}
	// The Skills extension is declared here, on the options, because the SDK reads capabilities from
	// them; tools and resources are still added from what is registered. Giving Capabilities drops
	// the SDK's default logging capability, which changes nothing: the server never logs to a client.
	caps := &mcp.ServerCapabilities{}
	caps.AddExtension(skillsExtension, nil)
	srv := mcp.NewServer(&mcp.Implementation{Name: "dropshelf", Version: cfg.Version}, &mcp.ServerOptions{
		// Rendered once from the instance representation: what this instance enables, and the one
		// cross-tool rule, read the platform guide before building a drop that uses it.
		Instructions: Instructions(cfg.Instance),
		Capabilities: caps,
	})
	for _, t := range s.tools() {
		t.register(srv)
	}
	s.resources(srv)
	s.skills(srv)
	return srv
}

// wrap serves srv over Streamable HTTP.
func wrap(srv *mcp.Server) http.Handler {
	return mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// Above write_drop_files's 5 MB decoded cap plus base64 and JSON overhead, so an inline payload
		// near the cap reaches the tool and the refusal an agent reads is the tool's, which names the
		// instance's limits, rather than the transport's bare 413. The SDK's default is 4 MiB.
		MaxRequestBodyBytes: 8 << 20,
		// The SDK's DNS rebinding guard refuses a request to a localhost address whose Host is not
		// localhost, which is every request behind a proxy on the same host. The guard protects
		// ambient credentials a browser would attach; this endpoint takes a bearer token only, so a
		// rebound page has nothing to send.
		DisableLocalhostProtection: true,
		// A tool's context ends when the agent's HTTP request does, so an agent that hangs up while
		// write_drop_files waits cancels the in-process API request and the poll stops, rather than
		// running on for a caller who is gone. The SDK leaves this off by default and applies it only
		// to requests on the 2026-07-28 protocol or newer, where the POST is the whole call. A client
		// that negotiated an older protocol is unaffected: in stateless mode its hang-up reaches no
		// handler, and a notifications/cancelled it sends arrives on a POST of its own that shares
		// nothing with the call, so the tool runs to its end, bounded by the deploy's own upload
		// timeout and the long poll, and its answer goes nowhere. The upload it made stands either
		// way, as one made with curl does.
		PropagateRequestCancellation: true,
	})
}

// toolSpec is one row of the table the annotations test walks.
type toolSpec struct {
	name     string
	register func(*mcp.Server)
}

func (s *server) tools() []toolSpec {
	return append([]toolSpec{
		{"list_drops", s.listDropsTool},
		{"get_drop", s.getDropTool},
		{"list_versions", s.listVersionsTool},
		{"create_upload", s.createUploadTool},
		{"publish_version", s.publishVersionTool},
		{"rename_drop", s.renameDropTool},
		{"update_drop", s.updateDropTool},
		{"share_drop", s.shareDropTool},
		{"get_platform_guide", s.platformGuideTool},
		{"delete_drop", s.deleteDropTool},
		{"list_comments", s.listCommentsTool},
		{"add_comment", s.addCommentTool},
		{"reply_to_comment", s.replyToCommentTool},
		{"write_drop_files", s.writeDropFilesTool},
		{"list_drop_files", s.listDropFilesTool},
		{"read_drop_files", s.readDropFilesTool},
		{"get_type_guide", s.typeGuideTool},
	}, append(append(append(s.fetchTools(), s.linkTools()...), s.dataTools()...), append(s.connectorTools(), s.listedTools()...)...)...)
}

func boolp(b bool) *bool { return &b }

// The annotation shapes every tool but ask_query is one of. openWorldHint is false on all of them:
// a tool that reaches only this instance is a closed world. ask_query has its own, askOpenWorld. They are hints for a client's confirmation
// prompts, not enforcement; the API's own checks run on every call regardless.
var (
	readOnly    = &mcp.ToolAnnotations{ReadOnlyHint: true, DestructiveHint: boolp(false), IdempotentHint: true, OpenWorldHint: boolp(false)}
	write       = &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(false), IdempotentHint: false, OpenWorldHint: boolp(false)}
	idempotent  = &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(false), IdempotentHint: true, OpenWorldHint: boolp(false)}
	destructive = &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(true), IdempotentHint: true, OpenWorldHint: boolp(false)}
	// anyRequest is fetch_from_drop's and run_query's: what a call does is the request's or the
	// source's tool's to say, so it is hinted as the most one can do, a delete, and as not safe to
	// repeat, a POST.
	anyRequest = &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(true), IdempotentHint: false, OpenWorldHint: boolp(false)}
)

var errNoToken = errors.New("mcp: the request carries no Authorization header")

// token is the caller's bearer credential, forwarded from the HTTP request the SDK received. The
// handler is mounted behind the bearer check, so a missing header here is a programming error
// rather than an unauthenticated agent.
func token(req *mcp.CallToolRequest) (string, error) { return bearer(req.Extra) }

// resourceToken is token for a resource read, which carries the same request extra.
func resourceToken(req *mcp.ReadResourceRequest) (string, error) { return bearer(req.Extra) }

func bearer(extra *mcp.RequestExtra) (string, error) {
	if tok := outer(extra).Get("Authorization"); tok != "" {
		return tok, nil
	}
	return "", errNoToken
}

// outer is the agent's HTTP request's header, which client.do reads User-Agent and X-Request-Id
// from. It is nil when the SDK handed the call no request extra.
func outer(extra *mcp.RequestExtra) http.Header {
	if extra == nil {
		return nil
	}
	return extra.Header
}

// ok is a successful result: one line of text and the decoded body as structured content.
func ok(summary string, structured any) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: summary}}, StructuredContent: structured}
}

// getJSON reads one JSON answer from the API. A non-2xx answer comes back as the tool error fail
// makes of it, with no drop named, so a 404 there is the API's own answer.
func (s *server) getJSON(ctx context.Context, hdr http.Header, tok, path string) (map[string]any, *mcp.CallToolResult, error) {
	return s.readJSON(ctx, hdr, tok, path, "")
}

// readJSON is getJSON for a path that names a drop and nothing narrower, whose 404 fail reports as
// no such drop: slugName.
func (s *server) readJSON(ctx context.Context, hdr http.Header, tok, path, slugName string) (map[string]any, *mcp.CallToolResult, error) {
	res, err := s.c.do(ctx, hdr, tok, "GET", path, nil, "")
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		fail, err := s.fail(ctx, hdr, tok, res, slugName)
		return nil, fail, err
	}
	var out map[string]any
	if err := decode(res, &out); err != nil {
		return nil, nil, err
	}
	return out, nil, nil
}
