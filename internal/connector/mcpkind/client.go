package mcpkind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sync/singleflight"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The errors of a member's connection are the connector's own, so a caller need not know the kind.
var (
	ErrNotConnected = connector.ErrNotConnected
	ErrNeedsReauth  = connector.ErrNeedsReauth
	ErrToolFailed   = connector.ErrToolFailed

	errCrossOrigin = errors.New("mcp: the server sent the request to another address, which is not followed")
)

// signInTimeout bounds one request to a sign-in server.
const signInTimeout = 10 * time.Second

// Client calls tools on MCP sources with members' own connections, and signs members in.
type Client struct {
	Store  store.Store
	Sealer *connector.Sealer
	// HTTP is the transport every request goes through; nil is http.DefaultTransport.
	HTTP http.RoundTripper
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// AllowHTTP is the instance's connectors.mcp.allowHTTP: whether a source, and its sign-in
	// server, may be at an http address.
	AllowHTTP bool
	// OnLost is called when a working connection starts to need a sign-in.
	OnLost func(sourceID, userID string)

	// refreshes makes one refresh of a connection serve every caller on this replica that finds
	// its token stale at the same time.
	refreshes singleflight.Group
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) base() http.RoundTripper {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultTransport
}

// plain is the client for the sign-in server's endpoints: no redirect is followed.
func (c *Client) plain() *http.Client {
	return &http.Client{Transport: c.base(), Timeout: signInTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// checkEndpoint holds an address the sign-in flow was told about to the instance's rule.
func (c *Client) checkEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		return fmt.Errorf("mcp: %q is not an address", endpoint)
	}
	if u.Scheme == "https" || (u.Scheme == "http" && c.AllowHTTP) {
		return nil
	}
	return fmt.Errorf("mcp: %s is not an https address", endpoint)
}

// guard is the transport of one member's calls to one source. It puts the member's token on a
// request to the source's own origin and refuses to send any other request at all.
type guard struct {
	base          http.RoundTripper
	origin, token string
	limit         int64
	unauthorized  atomic.Bool
	tooLarge      atomic.Bool
}

func (g *guard) RoundTrip(req *http.Request) (*http.Response, error) {
	if originOf(req.URL) != g.origin {
		return nil, errCrossOrigin
	}
	out := req.Clone(req.Context())
	if g.token != "" {
		out.Header.Set("Authorization", "Bearer "+g.token)
	}
	resp, err := g.base.RoundTrip(out)
	if err != nil {
		return nil, err
	}
	// Only a 401 that asks for a bearer token is the server refusing this one. A proxy in front of
	// the server answers 401 for reasons of its own, and that says nothing about the member.
	if resp.StatusCode == http.StatusUnauthorized && bearerChallenge(resp.Header.Values("WWW-Authenticate")) {
		g.unauthorized.Store(true)
	}
	resp.Body = &capped{rc: resp.Body, left: g.limit, hit: &g.tooLarge}
	return resp, nil
}

func bearerChallenge(headers []string) bool {
	for _, h := range headers {
		if len(h) >= 6 && strings.EqualFold(h[:6], "bearer") {
			return true
		}
	}
	return false
}

// capped stops a response that is larger than a source's answers may be.
type capped struct {
	rc   io.ReadCloser
	left int64
	hit  *atomic.Bool
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left <= 0 {
		c.hit.Store(true)
		return 0, connector.ErrTooLarge
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.rc.Read(p)
	c.left -= int64(n)
	return n, err
}

func (c *capped) Close() error { return c.rc.Close() }

// session opens an MCP session to the source as the holder of token.
func (c *Client) session(ctx context.Context, cfg Config, token string, maxBytes int64) (*mcp.ClientSession, *guard, error) {
	if err := cfg.CheckURL(c.AllowHTTP); err != nil {
		return nil, nil, fmt.Errorf("mcp: %w", err)
	}
	// The envelope and JSON escaping take room beyond the answer itself; past this the response is
	// cut off rather than read into memory.
	g := &guard{base: c.base(), origin: cfg.Origin(), token: token, limit: 2*maxBytes + 1<<20}
	hc := &http.Client{Transport: g, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if originOf(req.URL) != g.origin {
			return errCrossOrigin
		}
		if len(via) >= 5 {
			return errors.New("mcp: too many redirects")
		}
		return nil
	}}
	// One attempt: a tool call is never sent a second time on its own.
	t := &mcp.StreamableClientTransport{Endpoint: cfg.URL, HTTPClient: hc, MaxRetries: -1, DisableStandaloneSSE: true}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "dropshelf", Version: "1"}, nil).Connect(ctx, t, nil)
	if err != nil {
		return nil, g, err
	}
	return s, g, nil
}

// failure turns a failed request into the error its cause deserves.
func failure(ctx context.Context, g *guard, err error) error {
	switch {
	case g != nil && g.unauthorized.Load():
		return ErrNeedsReauth
	case g != nil && g.tooLarge.Load():
		return connector.ErrTooLarge
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return connector.ErrTimeout
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return &connector.SourceError{Msg: brief(err.Error())}
}

// brief is the beginning of what a server said went wrong. It is shown to people and kept with a
// query's statistics, and a server may repeat anything it was sent, at any length.
func brief(s string) string {
	const most = 300
	if len(s) <= most {
		return s
	}
	return strings.ToValidUTF8(s[:most], "") + "..."
}

// Call runs one tool on the source with the member's connection and returns its result as JSON:
// the structured content when the tool sends any, else its first text block as JSON when it is
// JSON, else that text as a JSON string. An answer over maxBytes is connector.ErrTooLarge, a
// context that ran out of time connector.ErrTimeout. The call is made once.
func (c *Client) Call(ctx context.Context, src *store.ConnectorSource, userID, tool string, args json.RawMessage, maxBytes int64) (json.RawMessage, error) {
	return c.call(ctx, src, userID, tool, args, maxBytes, false)
}

// CallReadOnly is Call for a call nobody is watching, such as one a member's agent asked for: the
// tool's own word that it only reads is read first, whatever the source lets a page call, and a
// tool that does not say so, or whose word cannot be read, is not called.
func (c *Client) CallReadOnly(ctx context.Context, src *store.ConnectorSource, userID, tool string, args json.RawMessage, maxBytes int64) (json.RawMessage, error) {
	return c.call(ctx, src, userID, tool, args, maxBytes, true)
}

func (c *Client) call(ctx context.Context, src *store.ConnectorSource, userID, tool string, args json.RawMessage, maxBytes int64, mustRead bool) (json.RawMessage, error) {
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return nil, err
	}
	token, used, err := c.token(ctx, src, cfg, userID)
	if err != nil {
		return nil, err
	}
	s, g, err := c.session(ctx, cfg, token, maxBytes)
	if err != nil {
		return nil, c.settle(ctx, src.ID, userID, used, failure(ctx, g, err))
	}
	defer func() { _ = s.Close() }()
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !cfg.Allows(tool) {
		return nil, fmt.Errorf("%w: %s is not one of source %s's tools", connector.ErrToolNotAllowed, tool, src.Name)
	}
	if cfg.Allow == AllowReadOnly || mustRead {
		// The source, or the caller, takes the tool's own word that it only reads, so the word is read now, from
		// the server that is about to be called: a tool that stops saying so stops running.
		offered, err := toolsOf(ctx, s, g)
		if err != nil {
			return nil, c.settle(ctx, src.ID, userID, used, err)
		}
		i := slices.IndexFunc(offered, func(t ToolInfo) bool { return t.Name == tool })
		switch {
		case i < 0:
			return nil, fmt.Errorf("%w: source %s has no tool %s", connector.ErrToolNotAllowed, src.Name, tool)
		case !offered[i].ReadOnly:
			return nil, fmt.Errorf("%w: %s does not say that it only reads", connector.ErrToolNotAllowed, tool)
		}
	}
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, c.settle(ctx, src.ID, userID, used, failure(ctx, g, err))
	}
	if userID != "" {
		_ = c.Store.Connectors().TouchConnection(ctx, src.ID, userID, c.now())
	}
	if res.IsError {
		return nil, fmt.Errorf("%w: %s", ErrToolFailed, brief(firstText(res)))
	}
	out, err := resultJSON(res)
	if err != nil {
		return nil, err
	}
	if int64(len(out)) > maxBytes {
		return nil, connector.ErrTooLarge
	}
	return out, nil
}

// settle records a connection the server refused, and passes err on. used is the connection the
// failed request took its token from.
func (c *Client) settle(ctx context.Context, sourceID, userID string, used time.Time, err error) error {
	if userID != "" && errors.Is(err, ErrNeedsReauth) {
		c.lose(context.WithoutCancel(ctx), sourceID, userID, used, "the server refused the sign-in")
	}
	return err
}

func firstText(res *mcp.CallToolResult) string {
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			return t.Text
		}
	}
	return "no message"
}

func resultJSON(res *mcp.CallToolResult) (json.RawMessage, error) {
	if res.StructuredContent != nil {
		return json.Marshal(res.StructuredContent)
	}
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			if json.Valid([]byte(t.Text)) {
				return json.RawMessage(t.Text), nil
			}
			return json.Marshal(t.Text)
		}
	}
	return json.RawMessage(`null`), nil
}

// ToolInfo is one tool a server offers. ReadOnly is a tool that says it only reads. Writes is a
// tool that describes itself and does not say so: it had the chance to and did not. A tool that
// describes nothing is neither.
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	ReadOnly    bool            `json:"readOnly"`
	Writes      bool            `json:"writes"`
}

// Tools lists the server's tools with the member's connection.
func (c *Client) Tools(ctx context.Context, src *store.ConnectorSource, userID string) ([]ToolInfo, error) {
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return nil, err
	}
	token, used, err := c.token(ctx, src, cfg, userID)
	if err != nil {
		return nil, err
	}
	tools, err := c.list(ctx, cfg, token)
	return tools, c.settle(ctx, src.ID, userID, used, err)
}

// list is the server's tools as the holder of token sees them.
func (c *Client) list(ctx context.Context, cfg Config, token string) ([]ToolInfo, error) {
	s, g, err := c.session(ctx, cfg, token, 4<<20)
	if err != nil {
		return nil, failure(ctx, g, err)
	}
	defer func() { _ = s.Close() }()
	return toolsOf(ctx, s, g)
}

// toolsOf reads the tools an open session's server offers.
func toolsOf(ctx context.Context, s *mcp.ClientSession, g *guard) ([]ToolInfo, error) {
	out := []ToolInfo{}
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, failure(ctx, g, err)
		}
		info := ToolInfo{Name: t.Name, Description: t.Description}
		if t.InputSchema != nil {
			if b, err := json.Marshal(t.InputSchema); err == nil {
				info.InputSchema = b
			}
		}
		if a := t.Annotations; a != nil {
			destructive := a.DestructiveHint != nil && *a.DestructiveHint
			info.ReadOnly = a.ReadOnlyHint && !destructive
			info.Writes = !info.ReadOnly
		}
		out = append(out, info)
	}
	return out, nil
}

// UseToken connects the member with a token they pasted, after the server accepts it.
func (c *Client) UseToken(ctx context.Context, src *store.ConnectorSource, userID, token string) error {
	cfg, err := StoredConfig(src.Config)
	if err != nil {
		return err
	}
	if cfg.Auth != AuthToken {
		return errors.New("mcp: this source takes no pasted token")
	}
	if token == "" {
		return errors.New("mcp: the token is empty")
	}
	if _, err := c.list(ctx, cfg, token); err != nil {
		return err
	}
	return c.putFor(ctx, src, cfg, userID, TokenSet{AccessToken: token, Static: true})
}

// Disconnect forgets the member's connection to the source.
func (c *Client) Disconnect(ctx context.Context, sourceID, userID string) error {
	return c.Store.Connectors().DeleteConnection(ctx, sourceID, userID)
}
