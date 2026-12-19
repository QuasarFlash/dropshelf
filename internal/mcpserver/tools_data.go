package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The data tools: design 2026-10-04 (data migration) section 9. Each is a thin call to its route
// with the caller's token; every rule is the API's.

const (
	maxImportDocs  = 1000
	maxImportBytes = 1 << 20
)

type collectionIn struct {
	Slug       string `json:"slug" jsonschema:"the drop's name, the first label of its address"`
	Collection string `json:"collection" jsonschema:"the collection"`
}

type shareCollectionIn struct {
	Slug       string `json:"slug" jsonschema:"the drop's name, the first label of its address"`
	Collection string `json:"collection" jsonschema:"the collection; it need not hold a document yet"`
	Unshare    bool   `json:"unshare,omitempty" jsonschema:"take the sharing back, so only a document's creator and the drop's owner, editors and admins change it"`
}

type listDocumentsIn struct {
	Slug       string   `json:"slug" jsonschema:"the drop's name, the first label of its address"`
	Collection string   `json:"collection" jsonschema:"the collection"`
	Where      []string `json:"where,omitempty" jsonschema:"filters, each field:op:value with ops eq ne gt gte lt lte in, at most 8"`
	OrderBy    string   `json:"orderBy,omitempty" jsonschema:"a top-level field, rev, createdAt or updatedAt; default createdAt"`
	Order      string   `json:"order,omitempty" jsonschema:"asc or desc"`
	Limit      int      `json:"limit,omitempty" jsonschema:"1 to 200, default 50"`
	Cursor     string   `json:"cursor,omitempty" jsonschema:"the nextCursor of the previous page"`
}

type importIn struct {
	Slug       string           `json:"slug" jsonschema:"the drop's name, the first label of its address"`
	Collection string           `json:"collection" jsonschema:"the collection"`
	Documents  []map[string]any `json:"documents" jsonschema:"the documents, each as list_documents answers it or new; at most 1000 and 1 MB"`
	Force      bool             `json:"force,omitempty" jsonschema:"overwrite documents that changed since you read them"`
	DryRun     bool             `json:"dryRun,omitempty" jsonschema:"answer what the import would do and write nothing"`
}

type deleteDocsIn struct {
	Slug       string      `json:"slug" jsonschema:"the drop's name, the first label of its address"`
	Collection string      `json:"collection" jsonschema:"the collection"`
	IDs        []string    `json:"ids,omitempty" jsonschema:"the ids to delete; or pass documents instead"`
	Documents  []docTarget `json:"documents,omitempty" jsonschema:"the documents to delete with the rev each was read with, to refuse ones changed since"`
	Force      bool        `json:"force,omitempty" jsonschema:"delete documents even if their rev changed"`
}

type docTarget struct {
	ID  string `json:"id"`
	Rev int64  `json:"rev,omitempty"`
}

func collectionPath(slugName, collection string) string {
	return dropPath(slugName) + "/db/" + url.PathEscape(collection)
}

// dataTools are registered only when the instance enables the drop database (design section 9),
// so an agent is never offered a tool whose routes answer 404.
func (s *server) dataTools() []toolSpec {
	if !s.cfg.Instance.Platform.DB.Enabled {
		return nil
	}
	return []toolSpec{
		{"list_collections", s.listCollectionsTool},
		{"list_documents", s.listDocumentsTool},
		{"import_collection", s.importCollectionTool},
		{"delete_documents", s.deleteDocumentsTool},
		{"wipe_collection", s.wipeCollectionTool},
		{"share_collection", s.shareCollectionTool},
	}
}

// shareCollectionTool sets who may change a collection's documents from the drop's page. It is the
// one rule a page cannot set for itself, so a drop whose visitors all edit the same documents, a
// checklist or a board, does not work for a second member until someone with a tool has called this.
func (s *server) shareCollectionTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "share_collection", Description: "Let everyone who can open the drop change and delete every document of a collection from the drop's page, which a list or board that all visitors edit needs. Without it a visitor changes only the documents they created, and the owner, editors and admins change any. A document stored under a member's own id stays that member's even in a shared collection. The page cannot set this itself. The drop has to exist, the collection need not hold a document: for a new drop make it, which is a draft (create_upload or write_drop_files), share, then publish_version, so nobody opens the page before the collection is shared. unshare takes it back. Owner, editor or admin. list_collections shows which collections are shared.",
		Annotations: idempotent}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in shareCollectionIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		method, done := "PUT", "shared"
		if in.Unshare {
			method, done = "DELETE", "no longer shared"
		}
		hdr := outer(req.Extra)
		res, err := s.c.do(ctx, hdr, tok, method, collectionPath(in.Slug, in.Collection)+"/shared", nil, "")
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode >= 300 {
			notFound := res.StatusCode == http.StatusNotFound
			fail, err := s.fail(ctx, hdr, tok, res, in.Slug)
			if err != nil {
				return nil, nil, err
			}
			// Sharing before the first publish is the order a shared list needs, so a drop that
			// is not made yet is the likely reason for this 404, and the answer says what to do.
			if tc, isText := fail.Content[0].(*mcp.TextContent); isText && notFound && !in.Unshare {
				tc.Text += ". A new drop has to exist before a collection of it is shared: make it, which is a draft (create_upload or write_drop_files), call share_collection, then publish_version"
			}
			return fail, nil, nil
		}
		out := map[string]any{"collection": in.Collection, "shared": !in.Unshare}
		return ok(fmt.Sprintf("%s/%s is %s", in.Slug, in.Collection, done), out), out, nil
	})
}

// fetchPointer follows the refusal of a reading tool only a drop's owner or editor calls, where
// fetch_from_drop reads the same documents for anybody who may open the drop: a member who asks a
// question of a drop they do not edit is otherwise left with no way on.
func fetchPointer(fail *mcp.CallToolResult, collection string) *mcp.CallToolResult {
	if fail == nil || len(fail.Content) != 1 {
		return fail
	}
	txt, isText := fail.Content[0].(*mcp.TextContent)
	if !isText || !strings.Contains(txt.Text, "Only the owner, an editor or an admin") {
		return fail
	}
	txt.Text += " If you may open the drop, fetch_from_drop with path /_dropshelf/db/" + collection + " reads what its pages read."
	return fail
}

func (s *server) listCollectionsTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "list_collections", Description: "A drop's collections with their document counts and bytes, and the drop's totals against its limits. Owner, editor or admin.",
		Annotations: readOnly}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in slugIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		out, fail, err := s.readJSON(ctx, outer(req.Extra), tok, dropPath(in.Slug)+"/db", in.Slug)
		if err != nil || fail != nil {
			return fetchPointer(fail, "<collection>"), nil, err
		}
		cols, _ := out["collections"].([]any)
		noun := "collections"
		if len(cols) == 1 {
			noun = "collection"
		}
		return ok(fmt.Sprintf("%d %s in %s", len(cols), noun, in.Slug), out), out, nil
	})
}

func (s *server) listDocumentsTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "list_documents", Description: "Page through a collection's documents, filtered and ordered as the drop's own list allows. Each document carries its rev; keep it, so a later import_collection or delete_documents refuses documents changed since. Owner, editor or admin.",
		Annotations: readOnly}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in listDocumentsIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{}
		for _, w := range in.Where {
			q.Add("where", w)
		}
		for k, v := range map[string]string{"orderBy": in.OrderBy, "order": in.Order, "cursor": in.Cursor} {
			if v != "" {
				q.Set(k, v)
			}
		}
		if in.Limit != 0 {
			q.Set("limit", strconv.Itoa(in.Limit))
		}
		path := collectionPath(in.Slug, in.Collection) + "/docs"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		page, fail, err := s.readJSON(ctx, outer(req.Extra), tok, path, in.Slug)
		if err != nil || fail != nil {
			return fetchPointer(fail, in.Collection), nil, err
		}
		items, _ := page["items"].([]any)
		noun := "documents"
		if len(items) == 1 {
			noun = "document"
		}
		return ok(fmt.Sprintf("%d %s from %s/%s", len(items), noun, in.Slug, in.Collection), page), page, nil
	})
}

func (s *server) importCollectionTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "import_collection",
		Description: "Merge up to 1000 documents into a collection in one transaction: each needs an id; one that exists is replaced whole, one that does not is created. " +
			"Dry-run first with dryRun. A document whose rev no longer matches is a conflict and nothing is written, unless force. " +
			"For more than 1000 documents call it several times, each call atomic on its own. Owner, editor or admin; an editor's new documents are theirs. " +
			"get_platform_guide with section outside has the recipe for moving a collection to a new shape.",
		Annotations: destructive}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in importIn) (*mcp.CallToolResult, any, error) {
		if len(in.Documents) > maxImportDocs {
			return invalidInput(fmt.Sprintf("import_collection takes at most %d documents a call; split them.", maxImportDocs)), nil, nil
		}
		// A document without an id gets a new one on every call, so a retried call would duplicate it.
		// Asking for ids keeps the tool safe to rerun, which its annotation promises.
		for i, d := range in.Documents {
			if id, _ := d["id"].(string); id == "" {
				return invalidInput(fmt.Sprintf("document %d has no id; give every document an id (up to 128 letters, digits, - and _, starting with a letter or digit) so a retry cannot duplicate it.", i+1)), nil, nil
			}
		}
		var body bytes.Buffer
		enc := json.NewEncoder(&body)
		// Counted as sent: HTML escaping would make <, > and & six bytes each against the cap.
		enc.SetEscapeHTML(false)
		for _, d := range in.Documents {
			if err := enc.Encode(d); err != nil {
				return nil, nil, err
			}
		}
		if body.Len() > maxImportBytes {
			return invalidInput("import_collection takes at most 1 MB of documents a call; split them."), nil, nil
		}
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		q := url.Values{}
		if in.Force {
			q.Set("force", "true")
		}
		if in.DryRun {
			q.Set("dryRun", "true")
		}
		path := collectionPath(in.Slug, in.Collection) + "/import"
		if len(q) > 0 {
			path += "?" + q.Encode()
		}
		return s.reportCall(ctx, req, tok, "POST", path, &body, "application/x-ndjson", in.Slug, "written", func(r map[string]any) string {
			verb := "imported into"
			if in.DryRun {
				verb = "would import into"
			}
			return fmt.Sprintf("%s %s/%s: %v created, %v recreated, %v replaced, %v unchanged", verb, in.Slug, in.Collection, r["created"], r["recreated"], r["replaced"], r["unchanged"])
		})
	})
}

func (s *server) deleteDocumentsTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "delete_documents", Description: "Delete up to 1000 chosen documents of a collection by id, in one transaction. Ids already gone are reported, not refused. Pass documents with the rev each was read with to refuse ones changed since. Owner, editor or admin.",
		Annotations: destructive}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in deleteDocsIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		payload := map[string]any{}
		if len(in.IDs) > 0 {
			payload["ids"] = in.IDs
		}
		if len(in.Documents) > 0 {
			payload["documents"] = in.Documents
		}
		b, _ := json.Marshal(payload)
		path := collectionPath(in.Slug, in.Collection) + "/docs"
		if in.Force {
			path += "?force=true"
		}
		return s.reportCall(ctx, req, tok, "DELETE", path, bytes.NewReader(b), "application/json", in.Slug, "deleted", func(r map[string]any) string {
			return fmt.Sprintf("deleted %v from %s/%s", r["deleted"], in.Slug, in.Collection)
		})
	})
}

func (s *server) wipeCollectionTool(srv *mcp.Server) {
	t := &mcp.Tool{Name: "wipe_collection", Description: "Delete every document of a collection. Read it first with list_documents if it may be needed again. Owner, editor or admin. " +
		"An editor should not wipe to restore a collection of per-member documents (each under its member's id): an editor's import refuses those ids, so the collection would stay empty.",
		Annotations: destructive}
	mcp.AddTool(srv, t, func(ctx context.Context, req *mcp.CallToolRequest, in collectionIn) (*mcp.CallToolResult, any, error) {
		tok, err := token(req)
		if err != nil {
			return nil, nil, err
		}
		hdr := outer(req.Extra)
		res, err := s.c.do(ctx, hdr, tok, "DELETE", collectionPath(in.Slug, in.Collection), nil, "")
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = res.Body.Close() }()
		if res.StatusCode >= 300 {
			fail, err := s.fail(ctx, hdr, tok, res, in.Slug)
			return fail, nil, err
		}
		out := map[string]any{"wiped": in.Collection}
		return ok(fmt.Sprintf("wiped %s/%s", in.Slug, in.Collection), out), out, nil
	})
}

// reportCall sends a request whose answer is a report on success and on the refusals that carry
// one (409, 422, 507): those come back as a tool error with the report as structured content, so
// an agent reads which lines or documents to fix. Anything else is fail's usual problem.
// slugName is the drop the call names: every 404 these routes give is about the drop, since a
// collection is never missing, so it is reported as "no such drop". verb is what "nothing was ..."
// says.
func (s *server) reportCall(ctx context.Context, req *mcp.CallToolRequest, tok, method, path string, body io.Reader, contentType, slugName, verb string, summary func(map[string]any) string) (*mcp.CallToolResult, any, error) {
	hdr := outer(req.Extra)
	res, err := s.c.do(ctx, hdr, tok, method, path, body, contentType)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusInsufficientStorage:
	default:
		fail, err := s.fail(ctx, hdr, tok, res, slugName)
		return fail, nil, err
	}
	var report map[string]any
	if err := decode(res, &report); err != nil {
		return nil, nil, err
	}
	switch res.StatusCode {
	case http.StatusConflict:
		return toolError("Some documents changed since they were read; nothing was "+verb+". Read them again, or pass force.", report), nil, nil
	case http.StatusUnprocessableEntity:
		msg := "Some documents are invalid; nothing was " + verb + "."
		if errs, _ := report["errors"].([]any); len(errs) > 0 {
			if first, _ := errs[0].(map[string]any); first != nil {
				if line, ok := first["line"].(float64); ok {
					msg = fmt.Sprintf("documents[%d] is invalid: %v; nothing was %s. errors lists the first 100, line N being documents[N-1], and errorsTotal counts all.", int(line)-1, first["reason"], verb)
				}
			}
		}
		return toolError(msg, report), nil, nil
	case http.StatusInsufficientStorage:
		return toolError(fmt.Sprintf("The drop would be over its %v limit; nothing was %s.", report["quota"], verb), report), nil, nil
	}
	return ok(summary(report), report), report, nil
}
