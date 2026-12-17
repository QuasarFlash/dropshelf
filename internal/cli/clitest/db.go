package clitest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

// A drop's documents on the fake, for dropshelf db: enough of the import, list, delete and wipe
// semantics to test the CLI against (revs, conflicts, dry runs, invalid lines).

// Doc is one document: its own fields beside id and rev.
type Doc map[string]any

// DBOff makes every db route answer as an instance with the drop database off.
// Collections holds each drop's collections.

// SetDocs fills a collection.
func (s *Server) SetDocs(slug, coll string, docs ...Doc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.docs == nil {
		s.docs = map[string]map[string][]Doc{}
	}
	if s.docs[slug] == nil {
		s.docs[slug] = map[string][]Doc{}
	}
	s.docs[slug][coll] = docs
}

// Docs answers a collection's documents.
func (s *Server) Docs(slug, coll string) []Doc {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Doc(nil), s.docs[slug][coll]...)
}

func revOf(d Doc) int64 {
	switch v := d["rev"].(type) {
	case float64:
		return int64(v)
	case int:
		return int64(v)
	case int64:
		return v
	}
	return 0
}

func (s *Server) dbGate(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.DBOff {
		Problem(w, http.StatusNotFound, "Not found", "this instance does not enable the drop database", nil)
		return "", false
	}
	d, _, ok := s.dropFor(w, r, true)
	if !ok {
		return "", false
	}
	return d.Slug, true
}

func (s *Server) routeDB() {
	s.Mux.HandleFunc("GET /api/v1/drops/{slug}/db", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		names := []string{}
		for n := range s.docs[slug] {
			names = append(names, n)
		}
		sort.Strings(names)
		cols, total := []any{}, 0
		for _, n := range names {
			cols = append(cols, map[string]any{"name": n, "docs": len(s.docs[slug][n]), "bytes": 10 * len(s.docs[slug][n])})
			total += len(s.docs[slug][n])
		}
		JSON(w, http.StatusOK, map[string]any{"docs": total, "bytes": 10 * total, "limits": map[string]any{"maxDocsPerDrop": 10000, "maxBytesPerDrop": 1 << 20, "maxImportBytes": s.MaxImport}, "collections": cols})
	})
	s.Mux.HandleFunc("GET /api/v1/drops/{slug}/db/{coll}/docs", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var items []Doc
		for _, d := range s.docs[slug][r.PathValue("coll")] {
			keep := true
			for _, wh := range r.URL.Query()["where"] {
				parts := strings.SplitN(wh, ":", 3)
				if len(parts) != 3 {
					continue
				}
				// As the server reads a value: JSON when it parses, else a string.
				var lit any = parts[2]
				_ = json.Unmarshal([]byte(parts[2]), &lit)
				if parts[0] == "id" {
					if _, ok := lit.(string); !ok {
						Problem(w, http.StatusBadRequest, "Invalid filter", "id takes a string", nil)
						return
					}
				}
				if parts[1] == "eq" && fmt.Sprint(d[parts[0]]) != fmt.Sprint(lit) {
					keep = false
				}
			}
			if keep {
				items = append(items, d)
			}
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("cursor"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 {
			limit = 50
		}
		limit = min(limit, 200) // the API's largest page
		end := min(start+limit, len(items))
		page := map[string]any{"items": items[min(start, len(items)):end]}
		if end < len(items) {
			page["nextCursor"] = strconv.Itoa(end)
		}
		if page["items"] == nil {
			page["items"] = []any{}
		}
		JSON(w, http.StatusOK, page)
	})
	s.Mux.HandleFunc("GET /api/v1/drops/{slug}/db/{coll}/export", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		for _, d := range s.docs[slug][r.PathValue("coll")] {
			b, _ := json.Marshal(d)
			_, _ = w.Write(append(b, '\n'))
		}
	})
	s.Mux.HandleFunc("POST /api/v1/drops/{slug}/db/{coll}/import", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		body, _ := io.ReadAll(r.Body)
		dry, force := r.URL.Query().Get("dryRun") == "true", r.URL.Query().Get("force") == "true"
		s.mu.Lock()
		defer s.mu.Unlock()
		s.Imports = append(s.Imports, r.URL.RawQuery)
		s.ImportBodies = append(s.ImportBodies, string(body))
		coll := r.PathValue("coll")
		stored := map[string]Doc{}
		var order []string
		for _, d := range s.docs[slug][coll] {
			id := fmt.Sprint(d["id"])
			stored[id] = d
			order = append(order, id)
		}
		report := map[string]any{"dryRun": dry, "applied": false, "created": 0, "recreated": 0, "replaced": 0, "unchanged": 0, "authoredByYou": 0,
			"conflicts": []any{}, "conflictsTotal": 0, "errors": []any{}, "errorsTotal": 0}
		var errs, conflicts []any
		next := map[string]Doc{}
		sc := bufio.NewScanner(bytes.NewReader(body))
		line := 0
		for sc.Scan() {
			line++
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			var d Doc
			if err := json.Unmarshal(sc.Bytes(), &d); err != nil || d["id"] == nil {
				errs = append(errs, map[string]any{"line": line, "reason": "not a document with an id"})
				continue
			}
			id := fmt.Sprint(d["id"])
			old, exists := stored[id]
			same := len(d) == len(old) || len(d) == len(old)-1 && d["rev"] == nil
			for k, v := range d {
				if k != "rev" && fmt.Sprint(old[k]) != fmt.Sprint(v) {
					same = false
				}
			}
			switch {
			case s.ImportRefuses[id] != "":
				errs = append(errs, map[string]any{"line": line, "reason": s.ImportRefuses[id]})
			case exists && same:
				report["unchanged"] = report["unchanged"].(int) + 1
			case exists && revOf(d) != 0 && revOf(d) != revOf(old) && !force:
				conflicts = append(conflicts, map[string]any{"id": id, "read": revOf(d), "stored": revOf(old)})
			case !exists:
				made := "created"
				if revOf(d) != 0 {
					made = "recreated"
				}
				report[made] = report[made].(int) + 1
				d["rev"] = int64(1)
				next[id] = d
			default:
				report["replaced"] = report["replaced"].(int) + 1
				d["rev"] = revOf(old) + 1
				next[id] = d
			}
		}
		status := http.StatusOK
		switch {
		case len(errs) > 0:
			status = http.StatusUnprocessableEntity
			report["errors"], report["errorsTotal"] = errs, len(errs)
		case len(conflicts) > 0:
			status = http.StatusConflict
			report["conflicts"], report["conflictsTotal"] = conflicts, len(conflicts)
		case !dry:
			for id, d := range next {
				if _, ok := stored[id]; !ok {
					order = append(order, id)
				}
				stored[id] = d
			}
			var docs []Doc
			for _, id := range order {
				docs = append(docs, stored[id])
			}
			if s.docs == nil {
				s.docs = map[string]map[string][]Doc{}
			}
			if s.docs[slug] == nil {
				s.docs[slug] = map[string][]Doc{}
			}
			s.docs[slug][coll] = docs
			report["applied"] = true
		}
		JSON(w, status, report)
	})
	s.Mux.HandleFunc("DELETE /api/v1/drops/{slug}/db/{coll}/docs", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		var body struct {
			IDs  []string `json:"ids"`
			Docs []struct {
				ID  string `json:"id"`
				Rev int64  `json:"rev"`
			} `json:"documents"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if n := len(body.IDs) + len(body.Docs); n < 1 || n > 1000 {
			Problem(w, http.StatusBadRequest, "Invalid request", "Name 1 to 1000 documents.", nil)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.Deletes = append(s.Deletes, body.Docs...)
		coll := r.PathValue("coll")
		want := map[string]int64{}
		for _, id := range body.IDs {
			want[id] = 0
		}
		for _, d := range body.Docs {
			want[d.ID] = d.Rev
		}
		var conflicts []any
		for _, d := range s.docs[slug][coll] {
			if rev, ok := want[fmt.Sprint(d["id"])]; ok && rev != 0 && rev != revOf(d) && r.URL.Query().Get("force") != "true" {
				conflicts = append(conflicts, map[string]any{"id": d["id"], "read": rev, "stored": revOf(d)})
			}
		}
		if len(conflicts) > 0 {
			JSON(w, http.StatusConflict, map[string]any{"deleted": 0, "missing": []any{}, "conflicts": conflicts})
			return
		}
		var keep []Doc
		deleted := 0
		for _, d := range s.docs[slug][coll] {
			if _, ok := want[fmt.Sprint(d["id"])]; ok {
				deleted++
				continue
			}
			keep = append(keep, d)
		}
		s.docs[slug][coll] = keep
		JSON(w, http.StatusOK, map[string]any{"deleted": deleted, "missing": []any{}, "conflicts": []any{}})
	})
	s.Mux.HandleFunc("DELETE /api/v1/drops/{slug}/db/{coll}", func(w http.ResponseWriter, r *http.Request) {
		slug, ok := s.dbGate(w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.docs[slug], r.PathValue("coll"))
		w.WriteHeader(http.StatusNoContent)
	})
}
