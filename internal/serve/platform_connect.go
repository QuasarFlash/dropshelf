package serve

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// ConnectorRunner runs a stored query: connector.Runtime, or a test's stand-in.
type ConnectorRunner interface {
	Run(ctx context.Context, req connector.RunRequest) (*connector.Answer, error)
}

func (p *Platform) runner() ConnectorRunner {
	if p.Runner != nil {
		return p.Runner
	}
	if p.Connectors != nil {
		return p.Connectors
	}
	return nil
}

// connect is GET /_dropshelf/connect/{source}/{query} (design section 9): one of the served
// version's queries, by name, if its approval lets this visitor run it, with the request's
// parameters and the visitor's own viewer parameters.
func (p *Platform) connect(w http.ResponseWriter, r *http.Request) {
	run := p.runner()
	if run == nil {
		WriteProblem(w, r, http.StatusNotFound, "Not found", "")
		return
	}
	pr := platformRequestFrom(r.Context())
	ctx := r.Context()
	sourceName, name := r.PathValue("source"), r.PathValue("query")
	notFound := func() {
		WriteProblem(w, r, http.StatusNotFound, "No such query", fmt.Sprintf("This version of the drop has no query %s on source %s.", name, sourceName))
	}
	// The query as it stands now: its source, the approval read now and never the one the version
	// was deployed under (Review Focus 5), blocked when its source no longer allows it, and whose
	// connection serves it, as the access resolver answers.
	sq, err := connector.Served(ctx, p.Store, connector.ServedInput{Drop: pr.drop, DeployID: pr.deployID, Name: name, VisitorID: pr.principal.UserID, SourceName: sourceName})
	if errors.Is(err, store.ErrNotFound) {
		notFound()
		return
	}
	if err != nil {
		p.storeFailure(w, r, err)
		return
	}
	q, src, state, reason, ra, own := sq.Query, sq.Source, sq.State, sq.Reason, sq.RunAs, sq.Own
	manager := pr.preview && pr.editor
	switch state {
	case store.QueryApproved:
	case store.QueryPending:
		if !manager {
			WriteProblemCode(w, r, http.StatusForbidden, "pending", "Waiting for approval",
				fmt.Sprintf("Query %s is waiting for approval by an admin, so it cannot show data yet.", name))
			return
		}
	case store.QueryDenied:
		detail := fmt.Sprintf("An admin denied query %s.", name)
		if reason != "" {
			detail += " " + reason
		}
		WriteProblemCode(w, r, http.StatusForbidden, "denied", "Query denied", detail)
		return
	default:
		// Why names a grant and tables, which are the drop's managers' to read; a viewer learns only
		// that it is blocked (grants addendum 6).
		detail := fmt.Sprintf("Query %s is blocked since its source's access changed.", name)
		if manager && reason != "" {
			detail += " It " + reason + "."
		}
		WriteProblemCode(w, r, http.StatusForbidden, "blocked", "Query blocked", detail)
		return
	}

	kind, err := connector.KindOf(src)
	if err != nil {
		p.connectFailure(w, r, manager, err)
		return
	}
	// Viewer parameters come from the member's row: a visitor's cookie names the member and nothing
	// else of them.
	viewer := connector.Viewer{UserID: pr.principal.UserID, Email: pr.principal.Email}
	if len(q.ViewerParams) > 0 && pr.principal.UserID != "" {
		u, err := p.Users.Get(ctx, pr.principal.UserID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			p.storeFailure(w, r, err)
			return
		}
		if u != nil {
			viewer.Email, viewer.User = u.Email, u
		}
	}
	args, err := kind.Args(q, src, r.URL.Query(), viewer, p.Now())
	var pe *connector.ParamError
	if errors.As(err, &pe) {
		WriteProblemCode(w, r, http.StatusBadRequest, "bad_parameter", "Bad parameter", pe.Error())
		return
	}
	if err != nil {
		p.connectFailure(w, r, manager, err)
		return
	}

	cacheFor := src.CacheDefault
	if q.Cache != nil {
		cacheFor = *q.Cache
	}
	cacheFor = max(cacheFor, src.CacheMin)
	ans, err := run.Run(ctx, connector.RunRequest{Source: src, Query: q, DropID: pr.drop.ID, Args: args, ViewerID: pr.principal.UserID,
		CacheFor: cacheFor, Manager: manager, Info: connector.RunInfo{DropSlug: pr.drop.Slug, Query: name}, As: ra.Member})
	if err != nil {
		p.runFailure(w, r, manager, own, pr.principal.UserID != "", name, src, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	body := ans.Body
	_, _ = w.Write(body[:len(body)-1])
	if ra.Access != "" {
		_, _ = fmt.Fprintf(w, `,"access":%q`, ra.Access)
	}
	_, _ = fmt.Fprintf(w, `,"fetchedAt":%q,"cachedUntil":%q}`, ans.FetchedAt.UTC().Format(time.RFC3339Nano), ans.CachedUntil.UTC().Format(time.RFC3339Nano))
}

// runFailure answers a failed run (design section 9): the database's own words only to a manager
// on a preview address, since they can name tables and columns.
func (p *Platform) runFailure(w http.ResponseWriter, r *http.Request, manager, own, signedIn bool, name string, src *store.ConnectorSource, err error) {
	var limited *connector.RateLimitError
	var se *connector.SourceError
	switch {
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		WriteProblemCode(w, r, http.StatusTooManyRequests, "rate_limited", "Too many queries", "This drop ran more queries than it may in a minute. Try again shortly.")
	case errors.Is(err, connector.ErrBusy):
		w.Header().Set("Retry-After", strconv.Itoa(int(connector.BusyRetryAfter.Seconds())))
		WriteProblemCode(w, r, http.StatusServiceUnavailable, "busy", "Source busy", fmt.Sprintf("Source %s is answering as many queries as it may. Try again shortly.", src.Name))
	case errors.Is(err, connector.ErrTimeout):
		WriteProblemCode(w, r, http.StatusGatewayTimeout, "timeout", "Query timed out", fmt.Sprintf("Query %s ran longer than source %s allows (%s).", name, src.Name, src.Timeout))
	case errors.Is(err, connector.ErrTooManyRows):
		WriteProblemCode(w, r, http.StatusUnprocessableEntity, "too_large", "Too many rows",
			fmt.Sprintf("Query %s returned more than %d rows; aggregate it or add a LIMIT.", name, src.MaxRows))
	case errors.Is(err, connector.ErrTooLarge):
		WriteProblemCode(w, r, http.StatusUnprocessableEntity, "too_large", "Answer too large",
			fmt.Sprintf("Query %s's answer is larger than %d bytes; ask for less.", name, src.MaxBytes))
	case errors.As(err, &se):
		detail := fmt.Sprintf("Source %s could not answer query %s.", src.Name, name)
		if manager {
			detail += " The database said: " + se.Msg
		}
		WriteProblemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed", detail)
	case errors.Is(err, connector.ErrToolNotAllowed):
		// The source does not let a drop call this tool: it is not on its list, or it does not say
		// that it only reads. Which, is the drop's managers' to see.
		detail := fmt.Sprintf("Query %s is blocked: source %s does not allow the tool it calls.", name, src.Name)
		if manager {
			detail += " " + strings.TrimPrefix(err.Error(), connector.ErrToolNotAllowed.Error()+": ") + "."
		}
		WriteProblemCode(w, r, http.StatusForbidden, "blocked", "Query blocked", detail)
	case errors.Is(err, connector.ErrToolFailed):
		// The tool's own words can name what it reads, so they are the drop's managers' to see.
		detail := fmt.Sprintf("The tool behind query %s on source %s reported an error.", name, src.Name)
		if manager {
			detail += " It said: " + strings.TrimPrefix(err.Error(), connector.ErrToolFailed.Error()+": ")
		}
		WriteProblemCode(w, r, http.StatusBadGateway, "tool_error", "Tool failed", detail)
	case own && !signedIn && errors.Is(err, connector.ErrNotConnected):
		WriteProblemCode(w, r, http.StatusForbidden, "connect_required", "Not signed in",
			fmt.Sprintf("Query %s runs with each visitor's own access to source %s. Sign in to dropshelf and connect to it to load this drop's data.", name, src.Name))
	case own && errors.Is(err, connector.ErrNotConnected):
		WriteProblemCode(w, r, http.StatusForbidden, "connect_required", "Not connected",
			fmt.Sprintf("This drop loads its data with your own access, and you are not connected to source %s. Connect from the toolbar's Data item.", src.Name))
	case own && errors.Is(err, connector.ErrNeedsReauth):
		WriteProblemCode(w, r, http.StatusForbidden, "reconnect_required", "Sign in again",
			fmt.Sprintf("Source %s no longer accepts your sign-in. Sign in again from the toolbar's Data item.", src.Name))
	case connector.SourceNeedsNoSignIn(src) && (errors.Is(err, connector.ErrNotConnected) || errors.Is(err, connector.ErrNeedsReauth)):
		// The source is set up as one that asks nobody to sign in, and the server asked anyway.
		WriteProblemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed",
			fmt.Sprintf("Source %s asked for a sign-in, and it is set up as a server that asks for none. An admin changes how members sign in to it.", src.Name))
	case errors.Is(err, connector.ErrNotConnected), errors.Is(err, connector.ErrNeedsReauth):
		// The member whose connection a resolver chose has no working one just now.
		WriteProblemCode(w, r, http.StatusForbidden, "blocked", "Query blocked",
			fmt.Sprintf("Query %s is blocked: the access it runs with on source %s needs signing in again.", name, src.Name))
	default:
		p.connectFailure(w, r, manager, err)
	}
}

func (p *Platform) connectFailure(w http.ResponseWriter, r *http.Request, manager bool, err error) {
	p.Log.Error("connector run failed", "path", r.URL.Path, "error", err)
	detail := "The query could not be run."
	if manager {
		detail += " " + err.Error()
	}
	WriteProblemCode(w, r, http.StatusBadGateway, "source_failed", "Source failed", detail)
}
