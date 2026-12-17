// Package mcptest is a small MCP server with its own OAuth authorization server, for tests and the
// demo stack: a handful of tools whose answers a test can predict, bearer tokens that name a
// subject, and knobs to revoke a subject or redirect the endpoint.
package mcptest

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// handshakeToken stands in for no token on the requests OpenHandshake lets through.
const handshakeToken = "mcptest-handshake"

// Request is one request the server saw.
type Request struct {
	Method, Path, Authorization string
}

type grant struct {
	subject, clientID, redirectURI, challenge, resource string
}

// Server is the test MCP server. Mount Handler at the root of a host; the MCP endpoint is /mcp.
type Server struct {
	// Base is the server's own origin, such as http://127.0.0.1:1234; set it before serving.
	Base string
	// NoRegistration makes the authorization server refuse to register clients: a client then
	// needs ClientID, and ClientSecret when it is set.
	NoRegistration         bool
	ClientID, ClientSecret string
	// AccessTTL is the lifetime the token endpoint reports; zero is an hour.
	AccessTTL time.Duration
	// SlowFor is how long the slow tool waits; zero is two seconds.
	SlowFor time.Duration
	// TokenDelay is how long the token endpoint takes to answer, so that callers who would race
	// each other really do overlap.
	TokenDelay time.Duration
	// MetaIssuer, MetaToken, MetaAuthorize and MetaRegister replace what the authorization server's
	// metadata says, for a server that lies about itself; empty is the truth.
	MetaIssuer, MetaToken, MetaAuthorize, MetaRegister string
	// Words, when set, is what the tool words returns in place of its usual text.
	Words string
	// Unmarked makes every tool stop saying that it only reads, as a server whose tools changed.
	Unmarked bool
	// FailToolsList makes the server answer a request to list its tools with an error, as a
	// server that cannot say what its tools are.
	FailToolsList bool
	// Bare401 makes the MCP endpoint answer 401 with no Bearer challenge, as a proxy in front of it
	// might, whatever the token.
	Bare401 bool
	// NoMetadata makes the server describe no sign-in at all: the well-known addresses answer 404
	// and its 401 names no metadata, as a server that takes plain tokens does.
	NoMetadata bool
	// Open makes the server answer anyone, with no token, as the subject "anyone".
	Open bool
	// OpenHandshake makes the server answer the first request of a session with no token, and ask
	// for one for everything after it: a server that greets anyone and serves only members.
	OpenHandshake bool
	// NoResourceMeta hides only the protected-resource document, as an older server that describes
	// its sign-in at the root alone does.
	NoResourceMeta bool
	// RefreshError, when set, is the error the token endpoint answers every refresh with, such as
	// invalid_client for a client whose secret is wrong.
	RefreshError string
	// RefreshBare makes the token endpoint answer every refresh 401 with no error named, as some
	// servers answer a grant that is gone.
	RefreshBare bool
	// Scopes are the scopes the protected resource says it supports.
	Scopes []string
	// FailText is what the fails tool reports; empty is a short sentence.
	FailText string

	mu        sync.Mutex
	static    map[string]string // token -> subject
	access    map[string]string // access token -> subject
	refresh   map[string]grant  // refresh token -> grant
	codes     map[string]grant
	clients   map[string]bool
	revoked   map[string]bool
	redirect  string
	requests  []Request
	refreshes int
	calls     map[string]int
}

// New returns a server that serves nothing yet; set Base and mount Handler.
func New() *Server {
	return &Server{static: map[string]string{}, access: map[string]string{}, refresh: map[string]grant{},
		codes: map[string]grant{}, clients: map[string]bool{}, revoked: map[string]bool{}, calls: map[string]int{}}
}

// URL is the MCP endpoint.
func (s *Server) URL() string { return s.Base + "/mcp" }

// AddToken makes token a bearer token for subject, as a member would paste one.
func (s *Server) AddToken(token, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.static[token] = subject
}

// Revoke makes every token of subject stop working, and refuses its refresh tokens.
func (s *Server) Revoke(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked[subject] = true
}

// Restore undoes Revoke.
func (s *Server) Restore(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.revoked, subject)
}

// RedirectTo makes the MCP endpoint answer every request with a redirect to target; "" stops it.
func (s *Server) RedirectTo(target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.redirect = target
}

// Requests are the requests seen so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.requests...)
}

// Refreshes is how many refresh-token grants the token endpoint has answered.
func (s *Server) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshes
}

// Calls is how many times a tool has run.
func (s *Server) Calls(tool string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[tool]
}

func (s *Server) count(tool string) {
	s.mu.Lock()
	s.calls[tool]++
	s.mu.Unlock()
}

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Approve stands in for the member at the authorization page: it reads an authorization URL as the
// client built it, checks it, and returns the address the browser would be sent back to, carrying
// the code and the state.
func (s *Server) Approve(authURL, subject string) (string, error) {
	u, err := url.Parse(authURL)
	if err != nil {
		return "", err
	}
	if got, want := u.Scheme+"://"+u.Host+u.Path, s.Base+"/authorize"; got != want {
		return "", fmt.Errorf("authorization address is %s, want %s", got, want)
	}
	q := u.Query()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case q.Get("response_type") != "code":
		return "", fmt.Errorf("response_type is %q", q.Get("response_type"))
	case q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		return "", fmt.Errorf("no S256 code challenge")
	case q.Get("state") == "":
		return "", fmt.Errorf("no state")
	case q.Get("resource") != s.Base+"/mcp":
		return "", fmt.Errorf("resource is %q, want %q", q.Get("resource"), s.Base+"/mcp")
	case !s.clients[q.Get("client_id")]:
		return "", fmt.Errorf("client %q is not registered", q.Get("client_id"))
	}
	code := token()
	s.codes[code] = grant{subject: subject, clientID: q.Get("client_id"), redirectURI: q.Get("redirect_uri"),
		challenge: q.Get("code_challenge"), resource: q.Get("resource")}
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		return "", err
	}
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", q.Get("state"))
	back.RawQuery = bq.Encode()
	return back.String(), nil
}

func (s *Server) subjectOf(authorization string) (string, bool) {
	if s.OpenHandshake && authorization == "Bearer "+handshakeToken {
		return "anyone", true
	}
	if s.Open {
		return "anyone", true
	}
	tok, ok := strings.CutPrefix(authorization, "Bearer ")
	if !ok {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub, ok := s.static[tok]
	if !ok {
		sub, ok = s.access[tok]
	}
	if !ok || s.revoked[sub] {
		return "", false
	}
	return sub, true
}

// Handler serves the MCP endpoint, the two metadata documents, registration and the token endpoint.
func (s *Server) Handler() http.Handler {
	if s.ClientID != "" {
		s.clients[s.ClientID] = true
	}
	mux := http.NewServeMux()
	mcpHandler := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		sub, _ := s.subjectOf(r.Header.Get("Authorization"))
		return s.server(sub)
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, DisableLocalhostProtection: true})
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Authorization: r.Header.Get("Authorization")})
		redirect := s.redirect
		s.mu.Unlock()
		if redirect != "" {
			http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
			return
		}
		if s.OpenHandshake && r.Header.Get("Authorization") == "" && r.Method == http.MethodPost {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"initialize"`)) || bytes.Contains(body, []byte(`notifications/initialized`)) {
				r.Header.Set("Authorization", "Bearer "+handshakeToken)
			}
		}
		if s.Bare401 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if s.FailToolsList && r.Method == http.MethodPost {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte(`"tools/list"`)) {
				http.Error(w, "the tools cannot be listed", http.StatusInternalServerError)
				return
			}
		}
		if _, ok := s.subjectOf(r.Header.Get("Authorization")); !ok {
			challenge := `Bearer resource_metadata="` + s.Base + `/.well-known/oauth-protected-resource/mcp"`
			if s.NoMetadata {
				challenge = "Bearer"
			}
			w.Header().Set("WWW-Authenticate", challenge)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	writeJSON := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.NoMetadata || s.NoResourceMeta {
			http.NotFound(w, r)
			return
		}
		meta := map[string]any{"resource": s.Base + "/mcp", "authorization_servers": []string{s.Base}}
		if len(s.Scopes) > 0 {
			meta["scopes_supported"] = s.Scopes
		}
		writeJSON(w, http.StatusOK, meta)
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		if s.NoMetadata {
			http.NotFound(w, r)
			return
		}
		meta := map[string]any{"issuer": s.Base, "authorization_endpoint": s.Base + "/authorize", "token_endpoint": s.Base + "/token",
			"response_types_supported": []string{"code"}, "code_challenge_methods_supported": []string{"S256"},
			"grant_types_supported": []string{"authorization_code", "refresh_token"}}
		if !s.NoRegistration {
			meta["registration_endpoint"] = s.Base + "/register"
		}
		for k, v := range map[string]string{"issuer": s.MetaIssuer, "token_endpoint": s.MetaToken, "authorization_endpoint": s.MetaAuthorize,
			"registration_endpoint": s.MetaRegister} {
			if v != "" {
				meta[k] = v
			}
		}
		writeJSON(w, http.StatusOK, meta)
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		if s.NoRegistration {
			http.NotFound(w, r)
			return
		}
		var body struct {
			RedirectURIs []string `json:"redirect_uris"`
			ClientName   string   `json:"client_name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.RedirectURIs) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
			return
		}
		id := "client-" + token()
		s.mu.Lock()
		s.clients[id] = true
		s.mu.Unlock()
		writeJSON(w, http.StatusCreated, map[string]any{"client_id": id, "redirect_uris": body.RedirectURIs, "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		clientID, secret := r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
		if u, p, ok := r.BasicAuth(); ok {
			clientID, secret = u, p
		}
		refuse := func(code string) { writeJSON(w, http.StatusBadRequest, map[string]string{"error": code}) }
		time.Sleep(s.TokenDelay)
		if s.RefreshBare && r.PostForm.Get("grant_type") == "refresh_token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if s.RefreshError != "" && r.PostForm.Get("grant_type") == "refresh_token" {
			refuse(s.RefreshError)
			return
		}
		if s.ClientSecret != "" && clientID == s.ClientID && secret != s.ClientSecret {
			refuse("invalid_client")
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var g grant
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			code := r.PostForm.Get("code")
			var ok bool
			if g, ok = s.codes[code]; !ok {
				refuse("invalid_grant")
				return
			}
			delete(s.codes, code)
			sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
			switch {
			case base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge:
				refuse("invalid_grant")
				return
			case clientID != g.clientID || r.PostForm.Get("redirect_uri") != g.redirectURI:
				refuse("invalid_grant")
				return
			case r.PostForm.Get("resource") != g.resource:
				refuse("invalid_target")
				return
			}
		case "refresh_token":
			rt := r.PostForm.Get("refresh_token")
			var ok bool
			if g, ok = s.refresh[rt]; !ok || s.revoked[g.subject] || clientID != g.clientID {
				refuse("invalid_grant")
				return
			}
			// Refresh tokens rotate: the one just used is gone.
			delete(s.refresh, rt)
			s.refreshes++
		default:
			refuse("unsupported_grant_type")
			return
		}
		at, rt := token(), token()
		s.access[at] = g.subject
		s.refresh[rt] = g
		ttl := s.AccessTTL
		if ttl == 0 {
			ttl = time.Hour
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": at, "token_type": "Bearer", "refresh_token": rt, "expires_in": int(ttl.Seconds())})
	})
	return mux
}

type dayIn struct {
	Day string `json:"day,omitempty"`
	Op  string `json:"op,omitempty"`
}

type bigIn struct {
	N int `json:"n"`
}

type none struct{}

// server is the MCP server one request sees; its tools answer for subject.
func (s *Server) server(subject string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "mcptest", Version: "1"}, nil)
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: !s.Unmarked}
	text := func(v string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: v}}}
	}
	mcp.AddTool(srv, &mcp.Tool{Name: "sales_by_day", Description: "Sales per day.", Annotations: readOnly},
		func(_ context.Context, _ *mcp.CallToolRequest, in dayIn) (*mcp.CallToolResult, map[string]any, error) {
			s.count("sales_by_day")
			return nil, map[string]any{"rows": []map[string]any{{"day": "2026-11-01", "sales": 12}, {"day": "2026-11-02", "sales": 7}},
				"asked": map[string]any{"day": in.Day, "op": in.Op}, "as": subject}, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "whoami", Description: "Who the token names.", Annotations: readOnly},
		func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			s.count("whoami")
			return text(`{"subject":"` + subject + `"}`), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "words", Description: "Plain text.", Annotations: readOnly},
		func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			s.count("words")
			if s.Words != "" {
				return text(s.Words), nil, nil
			}
			return text("twelve drops today"), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "slow", Description: "Answers late.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ none) (*mcp.CallToolResult, any, error) {
			s.count("slow")
			d := s.SlowFor
			if d == 0 {
				d = 2 * time.Second
			}
			select {
			case <-time.After(d):
			case <-ctx.Done():
			}
			return text(`{"late":true}`), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "big", Description: "An answer of n bytes.", Annotations: readOnly},
		func(_ context.Context, _ *mcp.CallToolRequest, in bigIn) (*mcp.CallToolResult, any, error) {
			s.count("big")
			return text(strings.Repeat("x", in.N)), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "fails", Description: "Reports an error.", Annotations: readOnly},
		func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			s.count("fails")
			msg := "the warehouse is closed"
			if s.FailText != "" {
				msg = s.FailText
			}
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: msg}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "create_note", Description: "Writes a note.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false}},
		func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			s.count("create_note")
			return text(`{"created":true}`), nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "unlabelled", Description: "Says nothing about what it changes."},
		func(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
			s.count("unlabelled")
			return text(`{"ok":true}`), nil, nil
		})
	return srv
}
