package clitest

import "net/http"

// Source is an MCP server the fake instance connects.
type Source struct {
	Name      string
	Connected bool
	Tools     []string
	// Allow is the source's allow rule; empty is every read-only tool, which all of Tools are.
	Allow string
	// Listed are the tools a drop may call when Allow is listed.
	Listed []string
	// Down makes its tools answer 502, as a server that cannot be reached does.
	Down bool
}

func (s *Server) routeSources() {
	s.Mux.HandleFunc("GET /api/v1/connectors", func(w http.ResponseWriter, r *http.Request) {
		if _, ok := s.Member(r); !ok {
			Problem(w, http.StatusUnauthorized, "Unauthorized", "Log in or present a bearer token.", nil)
			return
		}
		if s.SourcesOff {
			Problem(w, http.StatusNotFound, "Not found", "This instance does not enable connectors.", nil)
			return
		}
		list := []map[string]any{}
		if len(s.Sources) > 0 {
			list = append(list, map[string]any{"name": "warehouse", "kind": "sql", "driver": "postgres", "grants": []any{}, "scope": map[string]any{}})
		}
		for _, x := range s.Sources {
			v := map[string]any{"name": x.Name, "kind": "mcp", "driver": "mcp", "connected": x.Connected, "auth": "token", "grants": []any{}, "scope": map[string]any{}}
			if x.Allow != "" {
				v["allow"], v["tools"] = x.Allow, x.Listed
			}
			list = append(list, v)
		}
		JSON(w, http.StatusOK, map[string]any{"sources": list})
	})
	s.Mux.HandleFunc("GET /api/v1/connectors/{name}", func(w http.ResponseWriter, r *http.Request) {
		for _, x := range s.Sources {
			if x.Name != r.PathValue("name") {
				continue
			}
			if x.Down || !x.Connected {
				Problem(w, http.StatusBadGateway, "Bad gateway", "The server cannot be reached.", nil)
				return
			}
			tools := []map[string]any{}
			for _, t := range x.Tools {
				tools = append(tools, map[string]any{"name": t, "readOnly": true, "inputSchema": map[string]any{"type": "object"}})
			}
			JSON(w, http.StatusOK, map[string]any{"name": x.Name, "kind": "mcp", "driver": "mcp", "tools": tools})
			return
		}
		Problem(w, http.StatusNotFound, "Not found", "No such source.", nil)
	})
}
