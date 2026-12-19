package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/admin"
	"github.com/dropshelf/dropshelf/internal/config"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/connector/mcpkind"
	"github.com/dropshelf/dropshelf/internal/store"
)

// The connector routes are mounted through the API's extension point (extend.go). Their operations
// are described in operations(), so their Operation is left zero.
func init() {
	RegisterFeature(Feature{Name: "connectors"})
	RegisterRoutes(
		Route{Method: "GET", Path: "/api/v1/admin/connectors", OperationID: "listConnectorSources", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).listConnectorSources }},
		Route{Method: "POST", Path: "/api/v1/admin/connectors", OperationID: "createConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).createConnectorSource }},
		Route{Method: "GET", Path: "/api/v1/admin/connectors/{id}", OperationID: "getConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).getConnectorSource }},
		Route{Method: "PATCH", Path: "/api/v1/admin/connectors/{id}", OperationID: "updateConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).updateConnectorSource }},
		Route{Method: "DELETE", Path: "/api/v1/admin/connectors/{id}", OperationID: "deleteConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).deleteConnectorSource }},
		Route{Method: "POST", Path: "/api/v1/admin/connectors/test", OperationID: "testConnectorFields", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).testConnectorFields }},
		Route{Method: "POST", Path: "/api/v1/admin/connectors/probe", OperationID: "probeConnectorServer", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).probeConnectorServer }},
		Route{Method: "GET", Path: "/api/v1/admin/connectors/{id}/members", OperationID: "listConnectorMembers", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).listConnectorMembers }},
		Route{Method: "POST", Path: "/api/v1/admin/connectors/{id}/test", OperationID: "testConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).testConnectorSource }},
		Route{Method: "POST", Path: "/api/v1/admin/connectors/{id}/recheck", OperationID: "recheckConnectorSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).recheckConnectorSource }},
		Route{Method: "GET", Path: "/api/v1/admin/connectors/{id}/catalog", OperationID: "getConnectorCatalog", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).connectorSourceCatalog }},
		Route{Method: "GET", Path: "/api/v1/admin/queries", OperationID: "listQueryApprovals", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).listQueryApprovals }},
		Route{Method: "POST", Path: "/api/v1/admin/queries/{drop}/{source}/{hash}/approve", OperationID: "approveQuery", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).decideQuery(true) }},
		Route{Method: "POST", Path: "/api/v1/admin/queries/{drop}/{source}/{hash}/deny", OperationID: "denyQuery", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).decideQuery(false) }},
		Route{Method: "PUT", Path: "/api/v1/admin/queries/{drop}/{source}/{hash}/note", OperationID: "setQueryNote", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).setQueryNote }},
		Route{Method: "GET", Path: "/api/v1/connectors", OperationID: "listSources", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).listMemberSources }},
		Route{Method: "GET", Path: "/api/v1/connectors/{name}", OperationID: "describeSource", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).describeMemberSource }},
		Route{Method: "POST", Path: "/api/v1/connectors/{name}/run", OperationID: "runQuery", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).runMemberQuery }},
		Route{Method: "GET", Path: "/api/v1/drops/{slug}/queries", OperationID: "listDropQueries", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).listDropQueries }},
		Route{Method: "PUT", Path: "/api/v1/admin/drops/{slug}/queries/{name}/listing-denial", OperationID: "denyListing", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).setListingDenial(true) }},
		Route{Method: "DELETE", Path: "/api/v1/admin/drops/{slug}/queries/{name}/listing-denial", OperationID: "allowListing", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).setListingDenial(false) }},
		Route{Method: "POST", Path: "/api/v1/drops/{slug}/queries/{name}/ask", OperationID: "askListedQuery", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).askListedQuery }},
		Route{Method: "GET", Path: "/api/v1/listed-queries", OperationID: "findListedQueries", Handler: func(d Deps) http.HandlerFunc { return (&handlers{Deps: d}).findListedQueries }},
	)
}

// Connector sources (design 2026-10-26 sections 4.1 and 14.1): admin routes over admin.Service. A
// credential goes in and never comes out: a source says only that it has one, or which environment
// variable holds it.

// ConnectorSourceRepr is a source as the admin panel shows it.
type ConnectorSourceRepr struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Driver string `json:"driver"`
	// BuiltIn marks the source the instance makes, which reads a drop's own documents. It is not
	// changed, tested or deleted.
	BuiltIn       bool                `json:"builtIn,omitempty"`
	Config        json.RawMessage     `json:"config"`
	Secret        string              `json:"secret"`
	Grants        []store.SourceGrant `json:"grants"`
	GrantsVersion int64               `json:"grantsVersion"`
	CacheDefault  string              `json:"cacheDefault"`
	CacheMin      string              `json:"cacheMin"`
	Timeout       string              `json:"timeout"`
	MaxRows       int                 `json:"maxRows"`
	MaxBytes      int64               `json:"maxBytes"`
	MaxConcurrent int                 `json:"maxConcurrent"`
	CreatedAt     time.Time           `json:"createdAt"`
	UpdatedAt     time.Time           `json:"updatedAt"`
	// Usage is on the list and on one source read, not on a write's answer.
	Usage *SourceUsageRepr `json:"usage,omitempty"`
	// Connections is how many members are connected, for a source that signs each member in; on the
	// list and on one source read.
	Connections *int `json:"connections,omitempty"`
}

// SourceUsageRepr is what the Sources and Grants tabs count.
type SourceUsageRepr struct {
	Grants    int   `json:"grants"`
	Drops     int   `json:"drops"`
	Waiting   int   `json:"waiting"`
	Blocked   int   `json:"blocked"`
	ErrorsDay int64 `json:"errorsDay"`
	// GrantQueries is every grant, in the source's order, with the served queries run under it,
	// then the role when an admin's queries run under it.
	GrantQueries []GrantQueriesRepr `json:"grantQueries"`
}

// GrantQueriesRepr is one grant, by its id, or the role, with the served queries run under it.
type GrantQueriesRepr struct {
	ID      string `json:"id,omitempty"`
	Kind    string `json:"kind"`
	Value   string `json:"value,omitempty"`
	Queries int    `json:"queries"`
}

func sourceUsageRepr(src *store.ConnectorSource, u admin.SourceUsage) *SourceUsageRepr {
	out := &SourceUsageRepr{Grants: len(src.Grants), Drops: u.Drops, Waiting: u.Waiting, Blocked: u.Blocked, ErrorsDay: u.ErrorsDay, GrantQueries: []GrantQueriesRepr{}}
	for _, g := range src.Grants {
		out.GrantQueries = append(out.GrantQueries, GrantQueriesRepr{ID: g.ID, Kind: g.Kind, Value: g.Value, Queries: u.GrantQueries[g.ID]})
	}
	if n := u.GrantQueries[store.GrantRole]; n > 0 {
		out.GrantQueries = append(out.GrantQueries, GrantQueriesRepr{Kind: store.GrantRole, Queries: n})
	}
	return out
}

func connectorSourceRepr(s *store.ConnectorSource) ConnectorSourceRepr {
	secret := "set"
	if len(s.SecretSealed) == 0 && s.SecretRef == "" {
		secret = "" // a source whose members each sign in may keep none
	}
	if s.SecretRef != "" {
		secret = "env:" + strings.TrimSuffix(strings.TrimPrefix(s.SecretRef, "${"), "}")
	}
	grants := s.Grants
	if grants == nil {
		grants = []store.SourceGrant{}
	}
	return ConnectorSourceRepr{ID: s.ID, Name: s.Name, Kind: s.Kind, Driver: s.Driver, BuiltIn: connector.BuiltIn(s), Config: s.Config, Secret: secret, Grants: grants, GrantsVersion: s.GrantsVersion,
		CacheDefault: shortDuration(s.CacheDefault), CacheMin: shortDuration(s.CacheMin),
		Timeout: shortDuration(s.Timeout), MaxRows: s.MaxRows, MaxBytes: s.MaxBytes, MaxConcurrent: s.MaxConcurrent,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt}
}

// connectorSourceBody is a create or an update: on an update a field left out keeps its value.
type connectorSourceBody struct {
	Name          *string              `json:"name"`
	Driver        *string              `json:"driver"`
	Config        json.RawMessage      `json:"config"`
	Secret        *string              `json:"secret"`
	Grants        *[]store.SourceGrant `json:"grants"`
	GrantsVersion *int64               `json:"grantsVersion"`
	CacheDefault  *string              `json:"cacheDefault"`
	CacheMin      *string              `json:"cacheMin"`
	Timeout       *string              `json:"timeout"`
	MaxRows       *int                 `json:"maxRows"`
	MaxBytes      *int64               `json:"maxBytes"`
	MaxConcurrent *int                 `json:"maxConcurrent"`
}

// input merges the body over cur (nil on a create) into the service's input.
func (b connectorSourceBody) input(cur *store.ConnectorSource) (admin.SourceInput, error) {
	in := admin.SourceInput{Secret: b.Secret}
	if cur != nil {
		in.Name, in.Driver, in.Config = cur.Name, cur.Driver, cur.Config
	}
	if b.Name != nil {
		in.Name = *b.Name
	}
	if b.Driver != nil {
		in.Driver = *b.Driver
	}
	if b.Config != nil {
		in.Config = b.Config
	}
	if in.Config == nil {
		in.Config = json.RawMessage(`{}`)
	}
	if b.Grants != nil {
		in.Grants = *b.Grants
		if in.Grants == nil {
			in.Grants = []store.SourceGrant{}
		}
	}
	if b.GrantsVersion != nil {
		in.GrantsVersion = *b.GrantsVersion
	}
	for _, d := range []struct {
		text *string
		to   **time.Duration
		name string
	}{{b.CacheDefault, &in.CacheDefault, "cacheDefault"}, {b.CacheMin, &in.CacheMin, "cacheMin"}, {b.Timeout, &in.Timeout, "timeout"}} {
		if d.text == nil {
			continue
		}
		var v config.Duration
		if err := v.UnmarshalText([]byte(*d.text)); err != nil {
			return in, &admin.InputError{Msg: d.name + " is a duration such as 30s, 15m or 1d."}
		}
		x := v.D()
		*d.to = &x
	}
	in.MaxRows, in.MaxBytes, in.MaxConcurrent = b.MaxRows, b.MaxBytes, b.MaxConcurrent
	return in, nil
}

// connectorsOn answers 404 when connectors are off on this instance, so their routes do not exist.
func (h *handlers) connectorsOn(w http.ResponseWriter, r *http.Request) bool {
	if h.Admin == nil || h.Admin.Connectors == nil {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "Connectors are off on this instance.")
		return false
	}
	return true
}

func (h *handlers) adminConnectors(w http.ResponseWriter, r *http.Request) bool {
	return h.connectorsOn(w, r) && requireAdmin(w, r)
}

func decodeSourceBody(w http.ResponseWriter, r *http.Request) (connectorSourceBody, bool) {
	var b connectorSourceBody
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", "Expected a source as JSON; an unknown field is refused.")
		return b, false
	}
	return b, true
}

// connectorErr answers what the source routes can fail with.
func (h *handlers) connectorErr(w http.ResponseWriter, r *http.Request, err error) {
	var ie *admin.InputError
	var inUse *store.InUseError
	var pub *admin.PublicDropsError
	switch {
	case errors.As(err, &ie):
		WriteProblem(w, r, http.StatusBadRequest, "Invalid source", ie.Msg)
	case errors.As(err, &pub):
		WriteDropsProblem(w, r, http.StatusConflict, "Used by public drops",
			"Queries in the live versions of these drops run under this grant, and everyone may see them. Make those drops restricted or private first, or deploy those queries under another grant: "+strings.Join(pub.Slugs, ", ")+".", pub.Slugs)
	case errors.As(err, &inUse):
		WriteDropsProblem(w, r, http.StatusConflict, "Source in use",
			"Kept versions of these drops read this source: "+strings.Join(inUse.Slugs, ", ")+". Delete those versions or drops first.", inUse.Slugs)
	case errors.Is(err, admin.ErrNoCatalog):
		WriteProblem(w, r, http.StatusConflict, "No tables", "This source is an MCP server: it has tools, not tables. Save it, connect to it, then load its tools.")
	case errors.Is(err, admin.ErrBuiltIn):
		WriteProblem(w, r, http.StatusConflict, "Built-in source",
			"This source is built in: it reads each drop's own documents, and it is not changed, tested or deleted.")
	case errors.Is(err, admin.ErrGrantsChanged):
		WriteProblem(w, r, http.StatusConflict, "Grants changed", "Another admin changed this source's grants since you read them. Reload them and save again.")
	case errors.Is(err, store.ErrConflict):
		WriteProblem(w, r, http.StatusConflict, "Name taken", "Another source has that name.")
	default:
		writeErr(w, r, err)
	}
}

func (h *handlers) listConnectorSources(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	srcs, err := h.Store.Connectors().ListSources(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	usage, err := h.Admin.SourceUsage(r.Context(), srcs)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := make([]ConnectorSourceRepr, len(srcs))
	for i := range srcs {
		out[i] = connectorSourceRepr(&srcs[i])
		out[i].Usage = sourceUsageRepr(&srcs[i], usage[srcs[i].ID])
		if out[i].Connections, err = h.connectionsOf(r, &srcs[i]); err != nil {
			writeErr(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out})
}

func (h *handlers) createConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	b, ok := decodeSourceBody(w, r)
	if !ok {
		return
	}
	in, err := b.input(nil)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	src, err := h.Admin.CreateSource(r.Context(), h.actorOf(r), in)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, connectorSourceRepr(src))
}

func (h *handlers) getConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	src, err := h.Store.Connectors().GetSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	usage, err := h.Admin.SourceUsage(r.Context(), []store.ConnectorSource{*src})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := connectorSourceRepr(src)
	out.Usage = sourceUsageRepr(src, usage[src.ID])
	if out.Connections, err = h.connectionsOf(r, src); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ImpactRepr is what a re-check did, or a dry run would do (grants addendum 5).
type ImpactRepr struct {
	Blocked   int        `json:"blocked"`
	Restored  int        `json:"restored"`
	Unchecked int        `json:"unchecked"`
	Drops     int        `json:"drops"`
	Stale     *time.Time `json:"stale,omitempty"`
}

func impactRepr(i admin.Impact) ImpactRepr {
	return ImpactRepr{Blocked: i.Blocked, Restored: i.Restored, Unchecked: i.Unchecked, Drops: i.Drops, Stale: i.Stale}
}

// updateConnectorSource changes a source. ?dryRun=true answers only the impact the grants in the
// body would have, and saves nothing.
func (h *handlers) updateConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	b, ok := decodeSourceBody(w, r)
	if !ok {
		return
	}
	cur, err := h.Store.Connectors().GetSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if r.URL.Query().Get("dryRun") == "true" {
		if b.Grants == nil {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid body", "A dry run takes the grants to try.")
			return
		}
		impact, err := h.Admin.GrantsImpact(r.Context(), cur.ID, *b.Grants)
		if err != nil {
			h.connectorErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"impact": impactRepr(impact)})
		return
	}
	if b.Grants != nil && b.GrantsVersion == nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", "Send grantsVersion with grants: the version you read them at, so a save over another admin's is refused.")
		return
	}
	in, err := b.input(cur)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	src, impact, err := h.Admin.UpdateSource(r.Context(), h.actorOf(r), cur.ID, in)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	out := map[string]any{}
	raw, _ := json.Marshal(connectorSourceRepr(src))
	_ = json.Unmarshal(raw, &out)
	switch {
	case impact == nil:
		out["impact"] = nil
	case impact.Err != "":
		out["impact"] = nil
		out["recheckError"] = "The grants are saved, but their queries could not be checked again. Check again from the Grants tab."
	default:
		out["impact"] = impactRepr(*impact)
	}
	writeJSON(w, http.StatusOK, out)
}

// recheckConnectorSource is Check again: the source's queries re-checked by hand.
func (h *handlers) recheckConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	impact, err := h.Admin.Recheck(r.Context(), h.actorOf(r), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, recheckOut(impact))
}

// recheckOut is Check again's answer: what it did, and recheckError when some of its writes failed,
// which a background re-check retries.
func recheckOut(i admin.Impact) map[string]any {
	out := map[string]any{"impact": impactRepr(i)}
	if i.Err != "" {
		out["recheckError"] = "Some of the source's queries could not be updated. They are checked again in the background; Check again to retry now."
	}
	return out
}

func (h *handlers) deleteConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	if err := h.Admin.DeleteSource(r.Context(), h.actorOf(r), r.PathValue("id")); err != nil {
		h.connectorErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) testConnectorSource(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	src, err := h.Store.Connectors().GetSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if connector.BuiltIn(src) {
		h.connectorErr(w, r, admin.ErrBuiltIn)
		return
	}
	if src.Kind != sqlKind {
		// A source that signs each member in is tested by reading its tools as the admin asking.
		tools, err := h.Admin.SourceTools(r.Context(), principal(r), src.Name)
		if err != nil {
			h.memberConnErr(w, r, src, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "error": "", "tools": tools})
		return
	}
	res, err := h.Admin.TestSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, testOut(res))
}

// probeConnectorServer checks an address before it is added as a source that signs each member in:
// whether a server answers there and how it says members sign in. It sends no credential and saves
// nothing.
func (h *handlers) probeConnectorServer(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	var body struct {
		URL string `json:"url"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"url": "https://..."}.`)
		return
	}
	body.URL = strings.TrimSpace(body.URL)
	if body.URL == "" || len(body.URL) > 2048 {
		WriteProblem(w, r, http.StatusBadRequest, "Bad request", "Send the server's address as url, at most 2,048 characters.")
		return
	}
	if h.Admin.MCP == nil {
		WriteProblem(w, r, http.StatusServiceUnavailable, "Not available", "This instance cannot reach MCP servers.")
		return
	}
	writeJSON(w, http.StatusOK, h.Admin.MCP.Probe(r.Context(), body.URL))
}

// SourceMemberRepr is one member's connection to a source that signs each member in, as an admin
// sees it. It carries no token.
type SourceMemberRepr struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Email       string    `json:"email"`
	Disabled    bool      `json:"disabled,omitempty"`
	State       string    `json:"state"`
	LastError   string    `json:"lastError,omitempty"`
	ConnectedAt time.Time `json:"connectedAt"`
}

// listConnectorMembers is who is connected to a source that signs each member in.
func (h *handlers) listConnectorMembers(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	src, err := h.Store.Connectors().GetSource(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := []SourceMemberRepr{}
	if src.Kind == sqlKind || connector.BuiltIn(src) {
		writeJSON(w, http.StatusOK, map[string]any{"members": out})
		return
	}
	conns, err := h.Store.Connectors().ConnectionsBySource(r.Context(), src.ID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	for _, c := range conns {
		m := SourceMemberRepr{ID: c.UserID, State: c.State, LastError: c.LastError, ConnectedAt: c.ConnectedAt}
		if u, err := h.Store.Users().Get(r.Context(), c.UserID); err == nil {
			m.Name, m.Email, m.Disabled = u.Name, u.Email, u.DisabledAt != nil
		} else if !errors.Is(err, store.ErrNotFound) {
			writeErr(w, r, err)
			return
		}
		out = append(out, m)
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out})
}

func testOut(res admin.TestResult) map[string]any {
	return map[string]any{"ok": res.OK, "error": res.Error, "relations": res.Relations, "covered": res.Covered, "roleWider": res.RoleWider}
}

// testConnectorFields is Test connection on the editor's typed fields, before a new source's first
// save or over the stored source ?source= names, whose credential it uses when the body has none.
func (h *handlers) testConnectorFields(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	b, ok := decodeSourceBody(w, r)
	if !ok {
		return
	}
	var cur *store.ConnectorSource
	if id := r.URL.Query().Get("source"); id != "" {
		var err error
		if cur, err = h.Store.Connectors().GetSource(r.Context(), id); err != nil {
			writeErr(w, r, err)
			return
		}
		if connector.BuiltIn(cur) {
			h.connectorErr(w, r, admin.ErrBuiltIn)
			return
		}
	}
	in, err := b.input(cur)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	id := ""
	if cur != nil {
		id = cur.ID
	}
	res, err := h.Admin.TestTyped(r.Context(), id, in)
	if err != nil {
		h.connectorErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, testOut(res))
}

// CatalogRelationRepr is one table or view a source's role can read.
type CatalogRelationRepr struct {
	Database  string             `json:"database,omitempty"`
	Schema    string             `json:"schema"`
	Name      string             `json:"name"`
	View      bool               `json:"view"`
	Columns   []connector.Column `json:"columns"`
	DependsOn []string           `json:"dependsOn,omitempty"`
}

func catalogRepr(cat connector.Catalog) []CatalogRelationRepr {
	out := make([]CatalogRelationRepr, 0, len(cat.Relations))
	for _, r := range cat.Relations {
		cols := r.Columns
		if cols == nil {
			cols = []connector.Column{}
		}
		var deps []string
		for _, d := range r.DependsOn {
			deps = append(deps, d.String())
		}
		out = append(out, CatalogRelationRepr{Database: r.Database, Schema: r.Schema, Name: r.Name, View: r.View, Columns: cols, DependsOn: deps})
	}
	return out
}

func (h *handlers) connectorSourceCatalog(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	cat, err := h.Admin.SourceCatalog(r.Context(), r.PathValue("id"), nil)
	if errors.Is(err, admin.ErrNoCatalog) {
		h.connectorErr(w, r, err)
		return
	}
	if err != nil {
		var se *connector.SourceError
		if errors.As(err, &se) {
			WriteProblem(w, r, http.StatusBadGateway, "Source failed", se.Msg)
			return
		}
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"relations": catalogRepr(cat)})
}

// shortDuration writes a duration the way the configuration does, 1d, 1h, 15m or 30s, rather than
// Go's 15m0s; config.Duration reads either back.
func shortDuration(d time.Duration) string {
	if d > 0 && d%(24*time.Hour) == 0 {
		return config.Duration(d).String()
	}
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// ApprovalRowRepr is one line of the admin's Queries list.
type ApprovalRowRepr struct {
	Drop   ApprovalDropRepr   `json:"drop"`
	Source ApprovalSourceRepr `json:"source"`
	Name   string             `json:"name"`
	Hash   string             `json:"hash"`
	SQL    string             `json:"sql"`
	// Tool is the tool a call names, for a query that calls an MCP server.
	Tool string `json:"tool,omitempty"`
	// Docs is what a query on the drop's own documents reads.
	Docs       json.RawMessage  `json:"docs,omitempty"`
	State      string           `json:"state"`
	Reason     string           `json:"reason"`
	Note       string           `json:"note"`
	PriorState string           `json:"priorState,omitempty"`
	DecidedBy  string           `json:"decidedBy,omitempty"`
	DecidedAt  time.Time        `json:"decidedAt"`
	DeployedBy string           `json:"deployedBy,omitempty"`
	BoundTo    []store.GrantRef `json:"boundTo"`
	Stats7d    QueryStatsRepr   `json:"stats7d"`
	// Listing is set for a query the drop's live version lists for members' agents.
	Listing *ListingRepr `json:"listing,omitempty"`
}

type ApprovalDropRepr struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
}

type ApprovalSourceRepr struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// QueryStatsRepr is a query's last seven days on this instance.
type QueryStatsRepr struct {
	Runs      int64      `json:"runs"`
	CacheHits int64      `json:"cacheHits"`
	Errors    int64      `json:"errors"`
	AvgMS     int64      `json:"avgMs"`
	MaxMS     int64      `json:"maxMs"`
	LastRunAt *time.Time `json:"lastRunAt"`
	LastError string     `json:"lastError,omitempty"`
	// Asks counts the asks of a listed query by members' agents, apart from the runs they started;
	// AsksStopped those that found no connection to run on.
	Asks        int64 `json:"asks"`
	AsksStopped int64 `json:"asksStopped"`
}

// ListingRepr is what a drop's live version says of offering a query to members' agents, and
// whether an admin stopped it. A query that is not listed has none.
type ListingRepr struct {
	// Name is the query's name in the live version, which a denial is addressed by. An admins'
	// row keeps the name its query first had, so the two differ after a rename.
	Name         string `json:"name"`
	Description  string `json:"description"`
	Note         string `json:"note"`
	Denied       bool   `json:"denied"`
	DeniedReason string `json:"deniedReason,omitempty"`
}

func queryStatsRepr(s store.QueryStat) QueryStatsRepr {
	avg := int64(0)
	if s.Runs > 0 {
		avg = s.TotalMS / s.Runs
	}
	return QueryStatsRepr{Runs: s.Runs, CacheHits: s.CacheHits, Errors: s.Errors, AvgMS: avg, MaxMS: s.MaxMS, LastRunAt: s.LastRunAt, LastError: s.LastError,
		Asks: s.Asks, AsksStopped: s.AsksStopped}
}

func (h *handlers) listQueryApprovals(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	q := r.URL.Query()
	opts := store.ApprovalListOptions{SourceID: q.Get("source"), State: q.Get("state"), Cursor: q.Get("cursor")}
	if u := q.Get("under"); u != "" {
		kind, value, _ := strings.Cut(u, ":")
		value = strings.TrimSpace(value)
		switch k, known := connector.LookupGrantKind(kind); {
		case kind == "", known && k.HasValue && value == "":
			WriteProblem(w, r, http.StatusBadRequest, "Invalid under", "under is <kind>:<value>, a kind with no value such as everyone, or role.")
			return
		case kind == store.GrantRole || (known && !k.HasValue):
			value = ""
		case known && kind == store.GrantEmail:
			// The address as grants store it; one that is not an address matches no grant.
			value = store.CanonicalEmail(value)
		}
		// A kind this server does not use is matched as written, so grants another version saved
		// can still be filtered.
		// A grant is found by who it is for now, then its queries by its id.
		opts.Under = &store.BoundUnder{Role: kind == store.GrantRole, IDs: []string{}}
		if kind != store.GrantRole {
			srcs, err := h.Store.Connectors().ListSources(r.Context())
			if err != nil {
				writeErr(w, r, err)
				return
			}
			for _, s := range srcs {
				for _, g := range s.Grants {
					if g.Kind == kind && g.Value == value && (opts.SourceID == "" || opts.SourceID == s.ID) {
						opts.Under.IDs = append(opts.Under.IDs, g.ID)
					}
				}
			}
		}
	}
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid limit", "limit must be between 1 and "+strconv.Itoa(maxLimit))
			return
		}
		opts.Limit = n
	}
	if slug := q.Get("drop"); slug != "" {
		d, err := h.Store.Drops().GetBySlug(r.Context(), slug)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		opts.DropID = d.ID
	}
	page, err := h.Admin.ListApprovals(r.Context(), opts)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	grants, err := h.grantsBySource(r.Context())
	if err != nil {
		writeErr(w, r, err)
		return
	}
	items := make([]ApprovalRowRepr, 0, len(page.Items))
	for _, a := range page.Items {
		row := ApprovalRowRepr{Name: a.FirstName, Hash: a.SQLHash, SQL: a.SQL, Tool: a.Tool, State: a.State, Reason: a.Reason, Note: a.Note, PriorState: a.PriorState,
			DecidedBy: a.DecidedBy, DecidedAt: a.DecidedAt, DeployedBy: a.DeployedBy, BoundTo: freshRefs(a.BoundTo, grants[a.SourceID]), Stats7d: queryStatsRepr(a.Stats7d)}
		if l := a.Listing; l.Listed && h.Admin.ListedQueries {
			row.Listing = &ListingRepr{Name: a.Name, Description: l.Description, Note: l.Note, Denied: l.Denied, DeniedReason: l.DeniedReason}
		}
		if a.Tool != "" {
			// A call runs on each visitor's own connection, under no grant.
			row.BoundTo = []store.GrantRef{}
		}
		if len(a.Docs) > 0 {
			// A read of the drop's own documents runs under no grant either.
			row.Docs, row.BoundTo = docsShown(a.Docs), []store.GrantRef{}
		}
		row.Drop.ID, row.Drop.Slug = a.DropID, a.DropSlug
		row.Source.ID, row.Source.Name = a.SourceID, a.SourceName
		items = append(items, row)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": page.NextCursor})
}

func (h *handlers) decideQuery(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !h.adminConnectors(w, r) {
			return
		}
		var body struct {
			Reason string `json:"reason"`
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"reason": "..."} or {}.`)
			return
		}
		dropID, sourceID, hash := r.PathValue("drop"), r.PathValue("source"), r.PathValue("hash")
		var err error
		if approve {
			err = h.Admin.Approve(r.Context(), h.actorOf(r), dropID, sourceID, hash)
		} else {
			err = h.Admin.Deny(r.Context(), h.actorOf(r), dropID, sourceID, hash, body.Reason)
		}
		switch {
		case errors.Is(err, admin.ErrBlockedByGrants):
			WriteProblem(w, r, http.StatusConflict, "Blocked by its grants",
				"The grant the query runs under no longer covers it. Widen that grant, have someone the grants cover deploy it again, or deny it.")
		case err != nil:
			writeErr(w, r, err)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}
}

// setQueryNote is the admins' note on a query in a drop, apart from its decision.
func (h *handlers) setQueryNote(w http.ResponseWriter, r *http.Request) {
	if !h.adminConnectors(w, r) {
		return
	}
	var body struct {
		Note *string `json:"note"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 8192))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil || body.Note == nil {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"note": "..."}; an empty note clears it.`)
		return
	}
	err := h.Admin.SetQueryNote(r.Context(), h.actorOf(r), r.PathValue("drop"), r.PathValue("source"), r.PathValue("hash"), *body.Note)
	var ie *admin.InputError
	switch {
	case errors.As(err, &ie):
		WriteProblem(w, r, http.StatusBadRequest, "Invalid note", ie.Msg)
	case err != nil:
		writeErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"note": strings.TrimSpace(*body.Note)})
	}
}

// memberSourceRepr is a source as a member who may use it sees it: no connection, no credential.
type memberSourceRepr struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Driver string `json:"driver"`
	// Scope is the member's own scope on the source: everything, or their grants' entries.
	Scope connector.Scope `json:"scope"`
	// Grants are the grants that name the member, with the rules a query of theirs runs under, and
	// never the admin's note or the grant's id.
	Grants []store.SourceGrant `json:"grants"`
	// Tools are the tools a drop may call, and Connected whether the caller is connected, for a
	// source that signs each member in.
	Tools     []string `json:"tools,omitempty"`
	Connected *bool    `json:"connected,omitempty"`
	// Allow is which tools a drop may call (readonly or listed) and Auth how members sign in.
	Allow string `json:"allow,omitempty"`
	Auth  string `json:"auth,omitempty"`
	// The source's limits a query is held to, so it can be written within them: how long an answer
	// is cached when the query says nothing, the shortest cache a query may ask for, and the most rows
	// an answer may have.
	CacheDefault string `json:"cacheDefault"`
	CacheMin     string `json:"cacheMin"`
	MaxRows      int    `json:"maxRows"`
}

func withoutNotes(gs []store.SourceGrant) []store.SourceGrant {
	out := make([]store.SourceGrant, len(gs))
	for i, g := range gs {
		g.Note, g.ID = "", ""
		out[i] = g
	}
	return out
}

// grantsBySource is every source's grants, by source id, to name each binding's grantee.
func (h *handlers) grantsBySource(ctx context.Context) (map[string][]store.SourceGrant, error) {
	srcs, err := h.Store.Connectors().ListSources(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]store.SourceGrant, len(srcs))
	for _, s := range srcs {
		out[s.ID] = s.Grants
	}
	return out, nil
}

// freshRefs is a binding as a reader sees it: each grant named by who it is for now, since a grant
// given to someone else keeps its queries; a grant since removed keeps the name it was bound under.
func freshRefs(refs []store.GrantRef, grants []store.SourceGrant) []store.GrantRef {
	out := make([]store.GrantRef, len(refs))
	for i, r := range refs {
		out[i] = r
		for _, g := range grants {
			if r.Names(g) {
				out[i] = store.RefOf(g)
			}
		}
	}
	return out
}

// groupsOf is the caller's groups from their last sign-in.
func (h *handlers) groupsOf(r *http.Request) ([]string, error) {
	u, err := h.Store.Users().Get(r.Context(), principal(r).UserID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return u.Groups, nil
}

func (h *handlers) listMemberSources(w http.ResponseWriter, r *http.Request) {
	if !h.connectorsOn(w, r) {
		return
	}
	groups, err := h.groupsOf(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	srcs, err := h.Admin.SourcesFor(r.Context(), principal(r), groups)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := make([]memberSourceRepr, len(srcs))
	for i, s := range srcs {
		out[i] = memberSourceRepr{Name: s.Source.Name, Kind: s.Source.Kind, Driver: s.Source.Driver, Scope: s.Scope, Grants: withoutNotes(s.Grants),
			CacheDefault: shortDuration(s.Source.CacheDefault), CacheMin: shortDuration(s.Source.CacheMin), MaxRows: s.Source.MaxRows}
		if s.Source.Kind != sqlKind {
			cfg, err := mcpkind.StoredConfig(s.Source.Config)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			conn, err := h.Store.Connectors().GetConnection(r.Context(), s.Source.ID, principal(r).UserID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				writeErr(w, r, err)
				return
			}
			// A server that asks nobody to sign in needs no connection.
			connected := cfg.NoSignIn() || (err == nil && conn.State == store.ConnConnected)
			out[i].Tools, out[i].Connected = cfg.Tools, &connected
			out[i].Allow, out[i].Auth = cfg.Allow, cfg.Auth
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sources": out})
}

// memberSource is the named source if the caller may use it; any other source is a 404.
func (h *handlers) memberSource(w http.ResponseWriter, r *http.Request) (*store.ConnectorSource, []string, bool) {
	groups, err := h.groupsOf(r)
	if err != nil {
		writeErr(w, r, err)
		return nil, nil, false
	}
	src, err := h.Store.Connectors().GetSourceByName(r.Context(), r.PathValue("name"))
	// A source that signs each member in is every member's to use: it decides what they see.
	if err == nil && src.Kind == sqlKind && !connector.MayUse(connector.WhoOf(principal(r), groups), src) {
		err = store.ErrNotFound
	}
	if err == nil && connector.BuiltIn(src) {
		// Not a source to describe or to run on: a drop reads its own documents through a query.
		err = store.ErrNotFound
	}
	if err != nil {
		writeErr(w, r, err)
		return nil, nil, false
	}
	return src, groups, true
}

func (h *handlers) describeMemberSource(w http.ResponseWriter, r *http.Request) {
	if !h.connectorsOn(w, r) {
		return
	}
	src, groups, ok := h.memberSource(w, r)
	if !ok {
		return
	}
	if src.Kind != sqlKind {
		tools, err := h.Admin.SourceTools(r.Context(), principal(r), src.Name)
		if err != nil {
			h.memberConnErr(w, r, src, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": src.Name, "kind": src.Kind, "driver": src.Driver, "tools": tools})
		return
	}
	scope, _ := connector.ScopeFor(connector.WhoOf(principal(r), groups), src.Grants)
	cat, err := h.Admin.SourceCatalog(r.Context(), src.ID, &scope)
	if err != nil {
		var se *connector.SourceError
		if errors.As(err, &se) {
			WriteProblem(w, r, http.StatusBadGateway, "Source failed", se.Msg)
			return
		}
		writeErr(w, r, err)
		return
	}
	// A member sees what their scope admits directly; what a view reads behind it is not theirs to
	// name (grants addendum 2), so the views come without it.
	rels := catalogRepr(cat)
	for i := range rels {
		rels[i].DependsOn = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": src.Name, "driver": src.Driver, "relations": rels})
}

// runMemberQuery is run_query's transport (design section 14.3).
func (h *handlers) runMemberQuery(w http.ResponseWriter, r *http.Request) {
	if !h.connectorsOn(w, r) {
		return
	}
	src, groups, ok := h.memberSource(w, r)
	if !ok {
		return
	}
	var body struct {
		SQL    string            `json:"sql"`
		Params map[string]string `json:"params"`
		Tool   string            `json:"tool"`
		Args   json.RawMessage   `json:"args"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, connector.MaxQueriesBytes))
	dec.DisallowUnknownFields()
	err := dec.Decode(&body)
	if src.Kind != sqlKind {
		if err != nil || strings.TrimSpace(body.Tool) == "" || body.SQL != "" {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid body", fmt.Sprintf(`Source %s is an MCP server. Expected {"tool": "name", "args": {...}}.`, src.Name))
			return
		}
		out, err := h.Admin.RunTool(r.Context(), principal(r), src.Name, body.Tool, body.Args)
		if err != nil {
			h.memberConnErr(w, r, src, err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprintf(w, `{"result":%s,"fetchedAt":%q}`, out, h.Admin.Now().UTC().Format(time.RFC3339Nano))
		return
	}
	if err != nil || strings.TrimSpace(body.SQL) == "" || body.Tool != "" {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"sql": "SELECT ...", "params": {"name": "value"}}.`)
		return
	}
	a, err := h.Admin.RunAdHoc(r.Context(), principal(r), groups, src.Name, body.SQL, body.Params)
	if err != nil {
		h.runErr(w, r, src, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(a.Body[:len(a.Body)-1])
	_, _ = fmt.Fprintf(w, `,"fetchedAt":%q}`, a.FetchedAt.UTC().Format(time.RFC3339Nano))
}

// runErr answers a failed run_query. The caller may use the source, so the database's words are
// theirs to read.
func (h *handlers) runErr(w http.ResponseWriter, r *http.Request, src *store.ConnectorSource, err error) {
	var ce *connector.CheckError
	var pe *connector.ParamError
	var se *connector.SourceError
	var limited *connector.RateLimitError
	switch {
	case errors.As(err, &ce):
		WriteProblem(w, r, http.StatusBadRequest, "Query refused", ce.Msg)
	case errors.As(err, &pe):
		WriteProblem(w, r, http.StatusBadRequest, "Bad parameter", pe.Error())
	case errors.Is(err, connector.ErrTooManyRows):
		WriteProblem(w, r, http.StatusUnprocessableEntity, "Too many rows", "run_query returns at most 100 rows; aggregate it or add a LIMIT.")
	case errors.Is(err, connector.ErrTooLarge):
		WriteProblem(w, r, http.StatusUnprocessableEntity, "Answer too large", fmt.Sprintf("The answer is larger than %d bytes; aggregate it or add a LIMIT.", src.MaxBytes))
	case errors.Is(err, connector.ErrTimeout):
		WriteProblem(w, r, http.StatusGatewayTimeout, "Query timed out", fmt.Sprintf("The query ran longer than source %s allows (%s).", src.Name, src.Timeout))
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int(limited.RetryAfter.Seconds())+1))
		WriteProblem(w, r, http.StatusTooManyRequests, "Too many queries", "Try again shortly.")
	case errors.Is(err, connector.ErrBusy):
		w.Header().Set("Retry-After", "1")
		WriteProblem(w, r, http.StatusServiceUnavailable, "Source busy", "Try again shortly.")
	case errors.As(err, &se):
		WriteProblem(w, r, http.StatusBadGateway, "Source failed", se.Msg)
	default:
		writeErr(w, r, err)
	}
}

// DropQueryRepr is one query of a drop's version, for its managers.
type DropQueryRepr struct {
	Name         string             `json:"name"`
	Source       string             `json:"source"`
	State        string             `json:"state"`
	Reason       string             `json:"reason"`
	Columns      []connector.Column `json:"columns"`
	ViewerParams []string           `json:"viewerParams"`
	Cache        string             `json:"cache"`
	BoundTo      []store.GrantRef   `json:"boundTo"`
	Runs7d       QueryStatsRepr     `json:"runs7d"`
	// Tool is the tool a query calls on an MCP server; empty for a statement.
	Tool string `json:"tool,omitempty"`
	// Docs is what a query on the drop's own documents reads.
	Docs json.RawMessage `json:"docs,omitempty"`
	// Listing is set for a query the live version lists for members' agents.
	Listing *ListingRepr `json:"listing,omitempty"`
}

func (h *handlers) listDropQueries(w http.ResponseWriter, r *http.Request) {
	if !h.connectorsOn(w, r) {
		return
	}
	drop, ok := h.dropFor(w, r)
	if !ok {
		return
	}
	can, err := access.CanEdit(r.Context(), h.Store.Grants(), principal(r), drop)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if !can {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "")
		return
	}
	deployID := ""
	if v := r.URL.Query().Get("version"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			WriteProblem(w, r, http.StatusBadRequest, "Invalid version", "version is a version number.")
			return
		}
		dep, err := h.Store.Deploys().DeployByVersion(r.Context(), drop.ID, n)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		deployID = dep.ID
	} else if drop.CurrentDeployID != nil {
		deployID = *drop.CurrentDeployID
	}
	out := []DropQueryRepr{}
	if deployID != "" {
		qs, err := h.Store.Connectors().DeployQueries(r.Context(), deployID)
		if err != nil {
			writeErr(w, r, err)
			return
		}
		// Every page: approvals outlive the versions that made them, and the list is ordered by
		// decision, so the live version's long-approved queries are the ones a first page would miss.
		rows := map[string]store.ApprovalRow{}
		opts := store.ApprovalListOptions{DropID: drop.ID, Limit: maxLimit}
		for {
			page, err := h.Admin.ListApprovals(r.Context(), opts)
			if err != nil {
				writeErr(w, r, err)
				return
			}
			for _, a := range page.Items {
				rows[a.SourceID+"|"+a.SQLHash] = a
			}
			if page.NextCursor == "" {
				break
			}
			opts.Cursor = page.NextCursor
		}
		// A listing is the live version's: an older version's is not in force, and none is while
		// listed queries are switched off.
		var denials map[string]string
		live := h.Admin.ListedQueries && drop.CurrentDeployID != nil && deployID == *drop.CurrentDeployID
		if live {
			if denials, err = h.Store.Connectors().ListingDenials(r.Context(), drop.ID); err != nil {
				writeErr(w, r, err)
				return
			}
		}
		names := map[string]string{}
		grants := map[string][]store.SourceGrant{}
		for _, q := range qs {
			if _, ok := names[q.SourceID]; !ok {
				src, err := h.Store.Connectors().GetSource(r.Context(), q.SourceID)
				if err != nil {
					writeErr(w, r, err)
					return
				}
				names[q.SourceID], grants[q.SourceID] = src.Name, src.Grants
			}
			row, known := rows[q.SourceID+"|"+q.SQLHash]
			state := store.QueryPending
			if known {
				state = row.State
			}
			var cols []connector.Column
			_ = json.Unmarshal(q.Columns, &cols)
			if cols == nil {
				cols = []connector.Column{}
			}
			cache := ""
			if q.Cache != nil {
				cache = shortDuration(*q.Cache)
			}
			item := DropQueryRepr{Name: q.Name, Source: names[q.SourceID], State: state, Reason: row.Reason, Columns: cols,
				ViewerParams: q.ViewerParams, Cache: cache, BoundTo: freshRefs(q.BoundTo, grants[q.SourceID]), Runs7d: queryStatsRepr(row.Stats7d), Tool: q.Tool, Docs: docsShown(q.Docs)}
			if live && q.Listed {
				reason, denied := denials[q.Name]
				item.Listing = &ListingRepr{Name: q.Name, Description: q.Description, Note: q.Note, Denied: denied, DeniedReason: reason}
			}
			if q.Tool != "" {
				// A call runs on each visitor's own connection, under no grant.
				item.BoundTo = []store.GrantRef{}
			}
			out = append(out, item)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"queries": out})
}

// sqlKind is the kind whose sources are databases; a source of any other kind signs each member in.
const sqlKind = "sql"

// connectionsOf is how many members are connected to a source that signs each of them in, and nil
// for a database.
func (h *handlers) connectionsOf(r *http.Request, src *store.ConnectorSource) (*int, error) {
	if src.Kind == sqlKind {
		return nil, nil
	}
	n, err := h.Store.Connectors().CountConnections(r.Context(), src.ID)
	if err != nil {
		return nil, err
	}
	return &n, nil
}

// memberConnErr answers what reading or calling a source with the caller's own connection can fail
// with. The caller may use the source, so the server's and the tool's words are theirs to read.
func (h *handlers) memberConnErr(w http.ResponseWriter, r *http.Request, src *store.ConnectorSource, err error) {
	var ie *admin.InputError
	var se *connector.SourceError
	where := h.PublicOrigin + "/connections"
	switch {
	case errors.Is(err, connector.ErrNotConnected):
		WriteProblemWith(w, r, http.StatusConflict, "Not connected",
			fmt.Sprintf("You are not connected to source %s. Connect at %s, then try again.", src.Name, where), map[string]any{"code": "connect_required", "connectUrl": where})
	case errors.Is(err, connector.ErrNeedsReauth):
		WriteProblemWith(w, r, http.StatusConflict, "Sign in again",
			fmt.Sprintf("Source %s no longer accepts your sign-in. Sign in again at %s, then try again.", src.Name, where), map[string]any{"code": "reconnect_required", "connectUrl": where})
	case errors.As(err, &ie):
		WriteProblem(w, r, http.StatusBadRequest, "Invalid request", ie.Msg)
	case errors.Is(err, connector.ErrToolNotAllowed):
		WriteProblem(w, r, http.StatusBadRequest, "Tool not allowed", strings.TrimPrefix(err.Error(), connector.ErrToolNotAllowed.Error()+": ")+".")
	case errors.Is(err, connector.ErrToolFailed):
		WriteProblem(w, r, http.StatusBadGateway, "Tool failed", strings.TrimPrefix(err.Error(), connector.ErrToolFailed.Error()+": "))
	case errors.Is(err, connector.ErrTooLarge):
		WriteProblem(w, r, http.StatusUnprocessableEntity, "Answer too large", fmt.Sprintf("The answer is larger than %d bytes; ask for less.", src.MaxBytes))
	case errors.Is(err, connector.ErrTimeout):
		WriteProblem(w, r, http.StatusGatewayTimeout, "Timed out", fmt.Sprintf("The call ran longer than source %s allows (%s).", src.Name, src.Timeout))
	case errors.As(err, &se):
		WriteProblem(w, r, http.StatusBadGateway, "Source failed", se.Msg)
	default:
		writeErr(w, r, err)
	}
}

// docsShown is a read of a collection as a caller sees it. The publish check keeps a condition's
// value as JSON text; here it is the value itself, so a list reads as a list. A parameter stays
// the text {{name}}. What does not read as a collection query goes out as it is.
func docsShown(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	type cond struct {
		Field string          `json:"field"`
		Op    string          `json:"op"`
		Value json.RawMessage `json:"value"`
	}
	var def connector.DocsDef
	if err := json.Unmarshal(raw, &def); err != nil {
		return raw
	}
	shown := struct {
		connector.DocsDef
		Where []cond `json:"where,omitempty"`
	}{DocsDef: def}
	for _, c := range def.Where {
		v := json.RawMessage(c.Value)
		if !json.Valid(v) {
			v, _ = json.Marshal(c.Value)
		}
		shown.Where = append(shown.Where, cond{Field: c.Field, Op: c.Op, Value: v})
	}
	out, err := json.Marshal(shown)
	if err != nil {
		return raw
	}
	return out
}
