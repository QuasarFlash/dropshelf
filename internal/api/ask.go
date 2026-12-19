package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/access"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// AskDropRepr is the drop an asked answer comes from: where to read it as a page, and which
// version's query answered.
type AskDropRepr struct {
	Slug    string `json:"slug"`
	URL     string `json:"url"`
	Version int    `json:"version"`
}

// AskAnswerRepr answers askListedQuery: what the drop's page gets for the query, cut to what an
// agent can read, with the writer's words on what it is and how to read it.
type AskAnswerRepr struct {
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	Note        string          `json:"note"`
	Drop        AskDropRepr     `json:"drop"`
	FetchedAt   string          `json:"fetchedAt"`
	// Complete is false when the result is a leading part; LeftOut then counts what was dropped,
	// as rows, items or bytes.
	Complete bool             `json:"complete"`
	LeftOut  map[string]int64 `json:"leftOut,omitempty"`
	// Hint is set on a cut answer: what an asker can do about it, which depends on whether the
	// query takes a parameter to narrow by.
	Hint string `json:"hint,omitempty"`
}

// cutHint is what to do about a cut answer. Only a query with a parameter can be asked for less.
func cutHint(q *store.DropQuery) string {
	var params []connector.Param
	if len(q.Params) > 0 {
		_ = json.Unmarshal(q.Params, &params)
	}
	var names []string
	for _, p := range params {
		if !slices.Contains(q.ViewerParams, p.Name) {
			names = append(names, p.Name)
		}
	}
	first := "This query takes no parameters, so asking again brings the same part."
	switch len(names) {
	case 0:
	case 1:
		first = "Another value for " + names[0] + " may bring a smaller answer."
	default:
		first = "Other values for " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1] + " may bring a smaller answer."
	}
	return first + " Do not add up, average or rank a cut result. A query of the same drop that counts or totals answers such a question whole: see what else the drop lists."
}

func problemCode(w http.ResponseWriter, r *http.Request, status int, code, title, detail string) {
	WriteProblemWith(w, r, status, title, detail, map[string]any{"code": code})
}

// askListedQuery is POST /api/v1/drops/{slug}/queries/{name}/ask: one listed query of a drop's
// live version, run as the drop's page runs it, for a member who may open the drop.
//
// Everything is checked again on every ask, since a name can be kept from a search made before
// the drop changed hands, was closed or stopped listing the query. A drop that is not there, one
// the caller may not open, one that expired, a name the live version does not have, a query that
// is not listed and a listing an admin denied all read as one answer, so an ask tells nothing
// that find does not.
func (h *handlers) askListedQuery(w http.ResponseWriter, r *http.Request) {
	if !h.listedOn(w, r) {
		return
	}
	ctx := r.Context()
	p := principal(r)
	now := h.Now()
	slug, name := r.PathValue("slug"), r.PathValue("name")
	// The answer names the query and never the drop, as every route that takes a drop's slug
	// answers for one the caller may not see: the address alone tells the two apart.
	none := func() {
		WriteProblem(w, r, http.StatusNotFound, "No such listed query",
			fmt.Sprintf("No listed query %s on that drop, or no such drop that you may open; find_queries has those you may ask.", name))
	}
	d, err := h.Store.Drops().GetBySlug(ctx, slug)
	if errors.Is(err, store.ErrNotFound) {
		none()
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	ok, err := access.CanView(ctx, h.Store.Grants(), p, d)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if !ok || (d.ExpiresAt != nil && !d.ExpiresAt.After(now)) || d.CurrentDeployID == nil {
		none()
		return
	}
	// Listed, and its listing not denied: the lookup settles both before anything else it reads.
	sq, err := connector.Served(ctx, h.Store, connector.ServedInput{Drop: d, DeployID: *d.CurrentDeployID, Name: name, VisitorID: p.UserID, ListedOnly: true})
	if errors.Is(err, store.ErrNotFound) {
		none()
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	q, src := sq.Query, sq.Source
	run := connector.RunRequest{Source: src, Query: q, DropID: d.ID, ViewerID: p.UserID, Ask: true,
		Info: connector.RunInfo{DropSlug: d.Slug, Query: name}, As: sq.RunAs.Member}
	// From here on the caller asked a query they may ask, and it is counted whatever comes of it.
	stopped := false
	defer func() { h.Admin.Connectors.CountAsk(run, stopped) }()

	// The query's state, in the words its page gives a viewer.
	switch sq.State {
	case store.QueryApproved:
	case store.QueryPending:
		problemCode(w, r, http.StatusForbidden, "pending", "Waiting for approval",
			fmt.Sprintf("Query %s is waiting for approval by an admin, so it cannot show data yet.", name))
		return
	case store.QueryDenied:
		detail := fmt.Sprintf("An admin denied query %s.", name)
		if sq.Reason != "" {
			detail += " " + sq.Reason
		}
		problemCode(w, r, http.StatusForbidden, "denied", "Query denied", detail)
		return
	default:
		problemCode(w, r, http.StatusForbidden, "blocked", "Query blocked", fmt.Sprintf("Query %s is blocked since its source's access changed.", name))
		return
	}

	values, ok := askParams(w, r)
	if !ok {
		return
	}
	kind, err := connector.KindOf(src)
	if err != nil {
		h.askFailure(w, r, sq, name, err)
		return
	}
	// Viewer parameters are the caller's own, from their row, whatever the request passes.
	viewer := connector.Viewer{UserID: p.UserID, Email: p.Email}
	if len(q.ViewerParams) > 0 {
		u, err := h.Store.Users().Get(ctx, p.UserID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeErr(w, r, err)
			return
		}
		if u != nil {
			viewer.Email, viewer.User = u.Email, u
		}
	}
	args, err := kind.Args(q, src, values, viewer, now)
	var pe *connector.ParamError
	if errors.As(err, &pe) {
		problemCode(w, r, http.StatusBadRequest, "bad_parameter", "Bad parameter", pe.Error())
		return
	}
	if err != nil {
		h.askFailure(w, r, sq, name, err)
		return
	}
	run.Args = args
	run.CacheFor = src.CacheDefault
	if q.Cache != nil {
		run.CacheFor = *q.Cache
	}
	run.CacheFor = max(run.CacheFor, src.CacheMin)
	ans, err := h.Admin.Connectors.Run(ctx, run)
	if err != nil {
		stopped = errors.Is(err, connector.ErrNotConnected) || errors.Is(err, connector.ErrNeedsReauth)
		h.askFailure(w, r, sq, name, err)
		return
	}
	result, complete, leftOut, err := cutAnswer(ans.Body, src.Kind == sqlKind || connector.BuiltIn(src))
	if errors.Is(err, errTooLarge) {
		problemCode(w, r, http.StatusUnprocessableEntity, "too_large", "Answer too large", "The answer is larger than 64 KB and cannot be cut. Ask with narrower inputs.")
		return
	}
	if err != nil {
		h.askFailure(w, r, sq, name, err)
		return
	}
	dep, err := h.Store.Deploys().Get(ctx, *d.CurrentDeployID)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	// The result goes out byte for byte as it was cut: the encoder's escaping for HTML would make
	// every < six bytes, and the answer many times what was measured.
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	out := AskAnswerRepr{Result: result, Description: q.Description, Note: q.Note,
		Drop:      AskDropRepr{Slug: d.Slug, URL: h.DropURL(d.Slug), Version: dep.Version},
		FetchedAt: ans.FetchedAt.UTC().Format(time.RFC3339Nano), Complete: complete, LeftOut: leftOut}
	if !complete {
		out.Hint = cutHint(q)
	}
	_ = enc.Encode(out)
}

// askParams reads an ask's parameters from its body, {"params": {"name": value}}, as the values a
// page's request carries in its address. No body is no parameters. A number or a boolean is read
// as its text; a list or an object is no value for a parameter. False when it answered.
func askParams(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	bad := func() (url.Values, bool) {
		WriteProblem(w, r, http.StatusBadRequest, "Invalid body", `Expected {"params": {"name": "value"}}, or no body for a query that takes none.`)
		return nil, false
	}
	if err != nil || len(raw) > 64<<10 {
		return bad()
	}
	values := url.Values{}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return values, true
	}
	var body struct {
		Params map[string]any `json:"params"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	// One object and nothing after it: null decodes into a struct without complaint, and so does
	// an object with more text behind it.
	if raw[0] != '{' || dec.Decode(&body) != nil {
		return bad()
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return bad()
	}
	for name, v := range body.Params {
		switch v := v.(type) {
		case nil:
		case string:
			values.Set(name, v)
		case json.Number:
			values.Set(name, v.String())
		case bool:
			values.Set(name, strconv.FormatBool(v))
		default:
			problemCode(w, r, http.StatusBadRequest, "bad_parameter", "Bad parameter", fmt.Sprintf("Parameter %s takes one value, not a list or an object.", name))
			return nil, false
		}
	}
	return values, true
}

// askFailure answers an ask that could not be run. The caller may open the drop and no more, so
// it reads what the drop's page tells a viewer: never the database's own words or the tool's,
// which can name what they read.
func (h *handlers) askFailure(w http.ResponseWriter, r *http.Request, sq *connector.ServedQuery, name string, err error) {
	src := sq.Source
	where := h.PublicOrigin + "/connections"
	var limited *connector.RateLimitError
	var se *connector.SourceError
	notConnected, needsReauth := errors.Is(err, connector.ErrNotConnected), errors.Is(err, connector.ErrNeedsReauth)
	switch {
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		problemCode(w, r, http.StatusTooManyRequests, "rate_limited", "Too many queries", "This drop ran more queries than it may in a minute. Try again shortly.")
	case errors.Is(err, connector.ErrBusy):
		w.Header().Set("Retry-After", strconv.Itoa(int(connector.BusyRetryAfter.Seconds())))
		problemCode(w, r, http.StatusServiceUnavailable, "busy", "Source busy", fmt.Sprintf("Source %s is answering as many queries as it may. Try again shortly.", src.Name))
	case errors.Is(err, connector.ErrTimeout):
		problemCode(w, r, http.StatusGatewayTimeout, "timeout", "Query timed out", fmt.Sprintf("Query %s ran longer than source %s allows (%s).", name, src.Name, src.Timeout))
	case errors.Is(err, connector.ErrTooManyRows), errors.Is(err, connector.ErrTooLarge):
		problemCode(w, r, http.StatusUnprocessableEntity, "too_large", "Answer too large",
			fmt.Sprintf("Query %s's answer is larger than source %s allows. Ask with narrower inputs.", name, src.Name))
	case errors.As(err, &se):
		problemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed", fmt.Sprintf("Source %s could not answer query %s.", src.Name, name))
	case errors.Is(err, connector.ErrToolNotAllowed):
		problemCode(w, r, http.StatusForbidden, "blocked", "Query blocked",
			fmt.Sprintf("Query %s cannot be asked: source %s does not allow the tool it calls, or the tool does not say that it only reads.", name, src.Name))
	case errors.Is(err, connector.ErrToolFailed):
		problemCode(w, r, http.StatusBadGateway, "tool_error", "Tool failed", fmt.Sprintf("The tool behind query %s on source %s reported an error.", name, src.Name))
	case sq.Own && notConnected:
		WriteProblemWith(w, r, http.StatusConflict, "Not connected",
			fmt.Sprintf("Query %s runs with your own access to source %s, and you are not connected to it. Connect at %s, then ask again.", name, src.Name, where),
			map[string]any{"code": "connect_required", "connectUrl": where})
	case sq.Own && needsReauth:
		WriteProblemWith(w, r, http.StatusConflict, "Sign in again",
			fmt.Sprintf("Source %s no longer accepts your sign-in. Sign in again at %s, then ask again.", src.Name, where),
			map[string]any{"code": "reconnect_required", "connectUrl": where})
	case connector.SourceNeedsNoSignIn(src) && (notConnected || needsReauth):
		problemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed",
			fmt.Sprintf("Source %s asked for a sign-in, and it is set up as a server that asks for none. An admin changes how members sign in to it.", src.Name))
	case notConnected, needsReauth:
		// The member whose connection a resolver chose has no working one just now.
		problemCode(w, r, http.StatusForbidden, "blocked", "Query blocked",
			fmt.Sprintf("Query %s is blocked: the access it runs with on source %s needs signing in again.", name, src.Name))
	default:
		h.logger().Error("ask failed", "path", r.URL.Path, "error", err)
		problemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed", "The query could not be run.")
	}
}
