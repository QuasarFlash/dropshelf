// Package clitest is a fake dropshelf instance for the CLI's tests: the OAuth server, /me, and drops
// with versions, file lists and the publish rule, in memory. It speaks the API's shapes; it is not
// the API.
package clitest

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/dropshelf/dropshelf/internal/compat"
)

// Server is a fake instance.
type Server struct {
	*httptest.Server
	Mux *http.ServeMux

	mu sync.Mutex
	// Members by bearer token.
	Members map[string]Member
	// URLs is every request URL the fake saw, query included.
	URLs []string
	// Codes the authorization endpoint hands out, by code, with the PKCE challenge it was asked for.
	codes map[string]string
	// Refreshes counts refresh grants; refresh tokens rotate as rt-<n>.
	Refreshes int
	refresh   map[string]string // refresh token -> member's access token prefix
	// Revoked is every token posted to /oauth/revoke.
	Revoked []string
	// StateOverride, when set, is the state the authorization endpoint sends back instead of the
	// one it was given.
	StateOverride string
	// AccessTTL is the expires_in the token endpoint answers.
	AccessTTL int

	drops map[string]*Drop
	seq   int

	plans      map[string]*plan
	planBodies []map[string]any
	// Sends counts single-file sends, Zips zip sends, Abandoned abandoned plans.
	Sends, Zips, Abandoned int
	// HoldWait, when set, holds every GET /api/v1/deploys/{id} until it is closed.
	HoldWait chan struct{}
	// MismatchOnce makes the next single-file send a 422; QuotaFull makes every plan a 403.
	MismatchOnce, QuotaFull bool
	// FailFiles makes every file download a 500, single files and archives alike.
	FailFiles bool
	// InstanceVersion is the version GET /api/v1/instance and every answer's version header name;
	// "test" when empty. MinCLI is the oldest CLI it accepts, as compat.MinCLI is the server's.
	InstanceVersion, MinCLI string
	// MaxZipBytes, when set, refuses a larger zip send with 413, as the instance's cap does.
	MaxZipBytes int
	// ExtraNeed is appended to every plan's need list, as a server asking for paths it should not.
	ExtraNeed []string
	// BusyCommits answers that many commits 503, as a replica with too many deploys in flight.
	BusyCommits int
	// LoseCommitAnswer commits the next plan and then drops the connection, as a lost answer.
	LoseCommitAnswer bool

	assets     map[string][]Asset
	hostAuth   []string
	hostAgents []string
	// Host is the drops' own address; LocalHosts makes drop answers name it as each drop's url.
	Host *httptest.Server
	// UploadsTo is the drop an upload to Host lands on, and UploadAnswers what the next ones are
	// answered, in order: a zero one takes the file.
	UploadsTo     string
	UploadAnswers []UploadAnswer
	LocalHosts    bool
	// AssetsOff answers the asset routes as an instance with uploaded assets off.
	AssetsOff bool

	docs map[string]map[string][]Doc
	// DBOff answers every db route as an instance with the drop database off.
	DBOff bool
	// Imports is the query of every import, ImportBodies its body; Deletes every document named for
	// deletion with a rev.
	Imports      []string
	ImportBodies []string
	// ImportRefuses are ids whose line an import refuses, and why; MaxImport is the limit it names.
	ImportRefuses map[string]string
	MaxImport     int
	// Invitable are the members GET /api/v1/invitable knows, besides the one who asks.
	Invitable []Member
	Deletes   []struct {
		ID  string `json:"id"`
		Rev int64  `json:"rev"`
	}
	// Archives counts archive downloads.
	Archives int
	// Sources are the MCP servers the instance connects, beside a database when there are any; SourcesOff makes it an
	// instance with connectors switched off.
	Sources    []Source
	SourcesOff bool
	// healthHosts is the Host of every health request, which any host answers, as the server does.
	healthHosts []string
}

// HealthHosts is the Host of every GET /healthz the fake answered.
func (s *Server) HealthHosts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.healthHosts...)
}

// setupDrops mounts the drop routes; drops.go sets it.
var setupDrops func(*Server)

// Member is who a token signs in as.
type Member struct {
	ID, Email, Name string
}

// Alice is the member the fake signs everyone in as through OAuth.
var Alice = Member{ID: "U1", Email: "alice@example.com", Name: "Alice"}

func (s *Server) version() string {
	if s.InstanceVersion == "" {
		return "test"
	}
	return s.InstanceVersion
}

// New starts a fake instance; it stops with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{Mux: http.NewServeMux(), Members: map[string]Member{"pat-alice": Alice}, codes: map[string]string{},
		refresh: map[string]string{}, AccessTTL: 3600}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.URLs = append(s.URLs, r.URL.String())
		s.mu.Unlock()
		// The real server's own version handling, so the fake cannot drift from it.
		compat.Middleware(s.version(), s.MinCLI)(s.Mux).ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		s.Close()
		if s.Host != nil {
			s.Host.Close()
		}
	})
	if setupDrops != nil {
		setupDrops(s)
	}
	s.routeSources()
	s.Mux.HandleFunc("GET /oauth/authorize", s.authorize)
	s.Mux.HandleFunc("POST /oauth/token", s.token)
	s.Mux.HandleFunc("POST /oauth/revoke", s.revoke)
	s.Mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.healthHosts = append(s.healthHosts, r.Host)
		s.mu.Unlock()
		_, _ = w.Write([]byte("ok"))
	})
	s.Mux.HandleFunc("GET /api/v1/instance", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.Member(r); !ok {
			Problem(w, http.StatusUnauthorized, "Unauthorized", "Log in or present a bearer token.", nil)
			return
		}
		JSON(w, http.StatusOK, map[string]any{"version": s.version()})
	})
	s.Mux.HandleFunc("GET /api/v1/me", func(w http.ResponseWriter, r *http.Request) {
		m, ok := s.Member(r)
		if !ok {
			Problem(w, http.StatusUnauthorized, "Unauthorized", "Log in or present a bearer token.", nil)
			return
		}
		JSON(w, http.StatusOK, map[string]any{"id": m.ID, "email": m.Email, "name": m.Name, "admin": false})
	})
	s.Mux.HandleFunc("GET /api/v1/invitable", func(w http.ResponseWriter, r *http.Request) {
		items, q := []any{}, strings.ToLower(r.URL.Query().Get("q"))
		for _, m := range s.Invitable {
			if len(items) < 8 && strings.Contains(strings.ToLower(m.Name+" "+m.Email), q) {
				items = append(items, map[string]any{"id": m.ID, "email": m.Email, "name": m.Name})
			}
		}
		JSON(w, http.StatusOK, map[string]any{"items": items})
	})
	return s
}

// Member is the member a request's bearer token signs in as.
func (s *Server) Member(r *http.Request) (Member, bool) {
	tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.Members[tok]
	return m, ok
}

// JSON writes v.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// Problem writes a problem document with extra members.
func Problem(w http.ResponseWriter, status int, title, detail string, extra map[string]any) {
	body := map[string]any{"type": "about:blank", "title": title, "status": status, "detail": detail}
	for k, v := range extra {
		body[k] = v
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != s.URL+"/oauth/clients/dropshelf-cli.json" || q.Get("code_challenge_method") != "S256" || q.Get("resource") != s.URL {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	code := fmt.Sprintf("code-%d", len(s.codes)+1)
	s.codes[code] = q.Get("code_challenge")
	state := q.Get("state")
	if s.StateOverride != "" {
		state = s.StateOverride
	}
	s.mu.Unlock()
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {state}}.Encode(), http.StatusFound)
}

func (s *Server) issue(w http.ResponseWriter) {
	s.Refreshes++
	access, refresh := fmt.Sprintf("at-%d", s.Refreshes), fmt.Sprintf("rt-%d", s.Refreshes)
	s.Members[access] = Alice
	s.refresh[refresh] = access
	JSON(w, http.StatusOK, map[string]any{"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": s.AccessTTL})
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f := r.PostForm
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.Get("client_id") != s.URL+"/oauth/clients/dropshelf-cli.json" || f.Get("resource") != s.URL {
		JSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_client"})
		return
	}
	switch f.Get("grant_type") {
	case "authorization_code":
		challenge, ok := s.codes[f.Get("code")]
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge || !strings.HasPrefix(f.Get("redirect_uri"), "http://127.0.0.1:") {
			JSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		delete(s.codes, f.Get("code"))
		s.issue(w)
	case "refresh_token":
		old, ok := s.refresh[f.Get("refresh_token")]
		if !ok {
			JSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_grant"})
			return
		}
		delete(s.refresh, f.Get("refresh_token"))
		delete(s.Members, old)
		s.issue(w)
	default:
		JSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_grant_type"})
	}
}

func (s *Server) revoke(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	tok := r.PostForm.Get("token")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Revoked = append(s.Revoked, tok)
	if access, ok := s.refresh[tok]; ok {
		delete(s.Members, access)
		delete(s.refresh, tok)
	}
	w.WriteHeader(http.StatusOK)
}

// RefreshTokens is every refresh token still live.
func (s *Server) RefreshTokens() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for t := range s.refresh {
		out = append(out, t)
	}
	return out
}

// SawURLs is every request URL the fake saw.
func (s *Server) SawURLs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.URLs...)
}
