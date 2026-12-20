package api

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/dropshelf/dropshelf/internal/auth"
	"github.com/dropshelf/dropshelf/internal/connector"
	"github.com/dropshelf/dropshelf/internal/store"
)

// apiVersion is the version of the HTTP API, not of the binary. It changes when the surface does.
const apiVersion = "v0"

type object = map[string]any

func ref(name string) object { return object{"$ref": "#/components/schemas/" + name} }

func arrayOf(items object) object { return object{"type": "array", "items": items} }

// str describes a string field. An empty description is left out rather than emitted as an empty
// one: the document is read by people as well as by generators.
func str(desc string) object { return described(object{"type": "string"}, desc) }

func timestamp(desc string) object {
	return described(object{"type": "string", "format": "date-time"}, desc)
}

func described(o object, desc string) object {
	if desc != "" {
		o["description"] = desc
	}
	return o
}

func nullable(o object) object {
	c := object{}
	for k, v := range o {
		c[k] = v
	}
	c["type"] = []string{o["type"].(string), "null"}
	return c
}

func schema(required []string, props object) object {
	o := object{"type": "object", "properties": props}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

func pathParam(name, desc string) object {
	return object{"name": name, "in": "path", "required": true, "schema": object{"type": "string"}, "description": desc}
}

func queryParam(name, desc string, s object) object {
	return object{"name": name, "in": "query", "required": false, "schema": s, "description": desc}
}

func revisionParam() object {
	p := queryParam("revision", "The archiveRevision of the drop you reviewed.", object{"type": "string"})
	p["required"] = true
	return p
}

// typeParam is a drop type. A create requires one; a redeploy may name the drop's own; a listing
// filters by any it is given, repeated.
func typeParam(desc string, required bool) object {
	return object{"name": "type", "in": "query", "required": required, "schema": object{"type": "string", "enum": slices.Clone(store.Types)}, "description": desc}
}

func typeFilter() object {
	return object{"name": "type", "in": "query", "required": false, "explode": true, "description": "Only drops of this type. Absent lists all drops; a type with no drops is an empty page.",
		"schema": object{"type": "array", "items": object{"type": "string"}}}
}

func jsonBody(desc string, s object) object {
	return object{"required": true, "description": desc, "content": object{"application/json": object{"schema": s}}}
}

// zipBody is the upload body of createDrop and redeployDrop. The archive's own top level is the drop
// root, which is why index.html belongs there rather than inside a folder. A missing index.html is
// only a warning on the deploy; what earns a 422 is an archive the structural checks refuse.
func zipBody() object {
	return object{"required": true, "description": "The drop as a zip archive. Its top level is the site root, so index.html belongs there and not inside a folder.",
		"content": object{"application/zip": object{"schema": object{"type": "string", "format": "binary"}}}}
}

// zipOrPlanBody is createDrop's and redeployDrop's body: a zip of every file, or a JSON plan of the
// files that changed (design 2026-11-11 section 6.3).
func zipOrPlanBody() object {
	return object{"required": true, "description": "The version as a zip archive (its top level is the site root), or, as application/json, a Plan of the files that changed since its base. A plan answers 201 with PlanAccepted, or 200 with {\"unchanged\": true} when it changes nothing; send the files it needs and call commitPlan.",
		"content": object{"application/zip": object{"schema": object{"type": "string", "format": "binary"}}, "application/json": object{"schema": ref("Plan")}}}
}

// ndjsonBody is an import's body: JSON Lines, one document per line.
func ndjsonBody() object {
	return object{"required": true, "description": "JSON Lines, one document per line, as exportCollection writes them. Blank lines are skipped.",
		"content": object{"application/x-ndjson": object{"schema": object{"type": "string"}}}}
}

// avatarImageTypes is the media types the avatar upload takes, in the document and in the same order
// the handler's own map is written in. Raster only: SVG is a script container.
var avatarImageTypes = []string{"image/png", "image/jpeg", "image/webp"}

// imageBody is the avatar upload body: the image itself, under one of the three media types.
func imageBody() object {
	content := object{}
	for _, ct := range avatarImageTypes {
		content[ct] = object{"schema": object{"type": "string", "format": "binary"}}
	}
	return object{"required": true, "description": "The image bytes. The declared type must match what the bytes actually are.", "content": content}
}

// imageResponse is an image answer. response() emits JSON or nothing, and neither describes a route
// that hands back the bytes of a picture.
func imageResponse(desc string) object {
	content := object{}
	for _, ct := range avatarImageTypes {
		content[ct] = object{"schema": object{"type": "string", "format": "binary"}}
	}
	return object{"description": desc, "content": content}
}

func response(desc string, s object) object {
	r := object{"description": desc}
	if s != nil {
		r["content"] = object{"application/json": object{"schema": s}}
	}
	return r
}

func problem(desc string) object {
	return object{"description": desc, "content": object{"application/problem+json": object{"schema": ref("Problem")}}}
}

type operation struct {
	summary     string
	description string
	params      []object
	requestBody object
	responses   object
	// security narrows the document's default when an operation takes fewer credentials than the API
	// as a whole. Nil means both schemes, which is what most operations accept; an empty list is a
	// public operation.
	security []object
}

// sessionOnly is the security of the token endpoints that refuse a bearer token.
var sessionOnly = []object{{"session": []string{}}}

// operations is the prose half of the document, keyed by operationId. The routes table supplies the
// method and path, so a handler that is mounted but not described, or described but not mounted, is
// an error from OpenAPI rather than a silent gap.
func operations() map[string]operation {
	unauthorized := problem("No session cookie or bearer token, or the credential is expired or revoked.")
	// Every route sits behind auth.Require, which answers 503 rather than 401 when the store backing
	// the credential does not answer. It is listed on every operation for the reason the agent guide
	// gives: a client told only about the 401 would discard or regenerate a credential that was never
	// the problem.
	authUnavailable := problem("The credential could not be checked, so it has not been rejected: retry in a moment rather than replacing it.")
	// The upload operations answer 503 for a cause of their own as well, and a status can be described
	// only once, so this names both. Only the deploy cause carries a Retry-After.
	deployUnavailable := problem("This replica has too many deploys in flight, or is shutting down, or the credential could not be checked. " +
		"Retry after Retry-After seconds when the response carries one, otherwise in a moment.")
	// Design 2026-10-04 section 7: administering a drop (visibility, people, deletion) is the owner's
	// and admins'; editing it (deploys, name, retention, data) is also an editor's.
	forbiddenOwner := problem("The caller is neither the drop's owner nor an admin, or the request failed the CSRF check.")
	forbiddenEditor := problem("The caller is not the drop's owner, an editor or an admin, or the request failed the CSRF check.")
	// A redeploy and a publish both make bytes live, so both can meet the owner's storage quota.
	forbiddenOwnerOrQuota := problem("The caller is not the drop's owner, an editor or an admin, the owner's storage quota would be exceeded (the detail names the quota and the bytes in use), or the request failed the CSRF check.")
	notFound := problem("Unknown slug or id.")
	// The one query parameter both uploads take beyond their own, described once so the two cannot
	// drift apart.
	draftParam := queryParam("publish", "Optional. false uploads a draft: the deploy finishes as ready and nothing changes for visitors until it is published.",
		object{"type": "boolean"})
	noteParam := queryParam("note", "Optional. One line, at most 200 characters, on what this version changes and which comment or request it answers.",
		object{"type": "string", "maxLength": 200})
	archiveAction := func(summary, desc string) operation {
		return operation{summary: summary, description: desc + " Requires an owner or admin session.", security: sessionOnly,
			params:      []object{pathParam("slug", "The reserved drop name.")},
			requestBody: jsonBody("Confirm the current drop and archive settings.", ref("ArchiveConfirmation")),
			responses:   object{"200": response("The updated drop.", ref("Drop")), "400": problem("Missing revision."), "401": unauthorized, "403": problem("Access denied or the owner has no room."), "404": notFound, "409": problem("The drop changed, expired or has work in progress."), "415": problem("Declare application/json."), "503": authUnavailable}}
	}
	return map[string]operation{
		"archiveDrop": archiveAction("Archive a drop", "Stop hosting the drop and reserve its name. Keep its stored versions and data until deletion."),
		"restoreDrop": archiveAction("Restore an archived drop", "Restore the last published version at the same address for a fresh lifetime. Drafts stay unpublished."),
		"getMe": {summary: "Current user",
			responses: object{"200": response("The caller, with the limits that apply to them.", ref("Me")), "401": unauthorized, "503": authUnavailable}},
		"getInstance": {summary: "Instance settings the dashboard needs",
			description: "Auth mode, retention rules, upload limits and token lifetimes. Public consequences of the configuration, no secrets.",
			responses:   object{"200": response("The instance.", ref("Instance")), "401": unauthorized, "503": authUnavailable}},
		"checkSlug": {summary: "Is this slug available?",
			description: "200 either way: an unavailable name is an answer, not an error. A taken name comes back with up to three free alternatives in suggestions.",
			params:      []object{pathParam("slug", "The name to check.")},
			responses:   object{"200": response("Availability.", ref("SlugAvailability")), "401": unauthorized, "503": authUnavailable}},
		"listDrops": {summary: "List drops",
			description: "Active drops the caller owns, newest update first. all=true lists every active drop the caller may see.",
			params: []object{
				queryParam("state", "Use archived to list only your archived drops. Omit all and shared.", object{"type": "string", "enum": []string{"archived"}}),
				queryParam("all", "Every drop the caller may see, not only their own.", object{"type": "boolean"}),
				queryParam("shared", "The drops shared with the caller, as a viewer or an editor, rather than the caller's own.", object{"type": "boolean"}),
				queryParam("q", "Case-insensitive substring of the slug.", object{"type": "string"}),
				typeFilter(),
				queryParam("limit", "Page size, 1 to 200. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"}),
			},
			responses: object{"200": response("One page.", ref("DropPage")), "400": problem("Bad limit or a cursor this API did not issue."),
				"401": unauthorized, "503": authUnavailable}},
		"createDrop": {summary: "Create a drop from a zip",
			description: "Answers 202 as soon as the rows exist; the upload runs in the background. Poll getDeploy with wait= for the outcome. deploy.source is web for a session and api for a bearer token.",
			params: []object{
				typeParam("Required. The drop's type, fixed from now on; the instance's types are in getInstance.", true),
				queryParam("slug", "Optional. 1 to 53 lowercase letters, digits and hyphens, not starting or ending with a hyphen and without --. Generated when omitted.", object{"type": "string"}),
				queryParam("retention", "Optional. 1d to the instance maximum (365d by default), or forever when the instance allows it. Defaults to the instance default.", object{"type": "string"}),
				queryParam("visibility", "Optional. public (default), restricted, or private (the owner and admins alone).", object{"type": "string", "enum": []string{"public", "restricted", "private"}}),
				queryParam("name", "Optional. The drop's name, at most 120 characters. Absent, the page's title names the drop when the version goes live; present and blank, the drop has no name. A description is set with updateDrop once the drop exists.", object{"type": "string"}),
				draftParam, noteParam,
			},
			requestBody: zipOrPlanBody(),
			responses: object{"201": response("A plan was recorded (a JSON body). The query parameters do not apply; the plan carries them.", ref("PlanAccepted")),
				"202": response("Accepted.", ref("DeployAccepted")), "400": problem("Missing or unknown type, or an invalid slug, retention, visibility or plan."), "401": unauthorized,
				"403": problem("Per-user drop limit or storage quota reached (the quota's detail names the quota and the bytes in use), or CSRF."), "409": problem("Slug taken or reserved."), "413": problem("Zip larger than deploy.maxZipBytes."),
				"415": problem("Content-Type is not application/zip."), "422": problem("The zip was rejected by the structural checks; detail names the entry."),
				"503": deployUnavailable}},
		"getDropDB": {summary: "A drop's database usage",
			description: "Owner, editor or admin. Documents and bytes against the drop's effective limits, and a row per collection. 404 when the instance does not enable the drop database.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"200": response("Usage.", ref("DropDB")), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"exportCollection": {summary: "Export a collection",
			description: "Owner, editor or admin. JSON Lines, one document per line in createdAt order, each in the flat representation the drop host answers. The collection is read in pages rather than at one instant, so a document written while the export runs may or may not be in it.",
			params:      []object{pathParam("slug", "The drop."), pathParam("collection", "The collection.")},
			responses:   object{"200": object{"description": "The documents.", "content": object{"application/x-ndjson": object{"schema": object{"type": "string"}}}}, "400": problem("Not a collection name."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"importCollection": {summary: "Import documents into a collection",
			description: "Owner, editor or admin. Merges JSON Lines, one document per line as exportCollection writes them, in one transaction: equal data is unchanged, a line whose rev no longer matches is a conflict unless force, a document deleted since is created again. New documents keep their author for the owner and admins and are the importer's for an editor. Nothing is written on any error, conflict or full quota; a file naming more documents than the drop can hold answers 507 before its lines are checked; otherwise a file with invalid lines answers 422 and one with conflicts 409 even when it is also over a limit, which quota then names. dryRun writes nothing and answers the same status. Every import that is not a dry run is an audit event.",
			params: []object{pathParam("slug", "The drop."), pathParam("collection", "The collection."),
				queryParam("force", "Optional. true overwrites documents that changed since they were read.", object{"type": "boolean"}),
				queryParam("dryRun", "Optional. true answers the report and writes nothing.", object{"type": "boolean"})},
			requestBody: ndjsonBody(),
			responses: object{"200": response("Applied, or a dry run that found nothing wrong.", ref("ImportReport")),
				"400": problem("Not a collection name, or a query that is not true or false."), "401": unauthorized, "403": forbiddenEditor, "404": notFound,
				"409": response("A document changed since it was read; nothing was written.", ref("ImportReport")),
				"413": problem("The body is over platform.db.maxImportBytes."),
				"415": problem("Sent from a session with a body type a form could send; declare application/x-ndjson."),
				"422": response("A line is invalid; nothing was written. The report also names what the store would refuse in the lines that parsed.", ref("ImportReport")),
				"503": authUnavailable,
				"507": response("The final state is over a drop limit; nothing was written.", ref("ImportReport"))}},
		"listDocuments": {summary: "A page of a collection",
			description: "Owner, editor or admin. Documents in the flat representation exportCollection writes, filtered and ordered as the drop host's list is, for callers that cannot take a stream.",
			params: []object{pathParam("slug", "The drop."), pathParam("collection", "The collection."),
				queryParam("where", "Optional, repeated, at most 8. field:op:value with ops eq, ne, gt, gte, lt, lte, in.", object{"type": "array", "items": object{"type": "string"}, "maxItems": 8}),
				queryParam("orderBy", "Optional. A top-level field, rev, createdAt or updatedAt; default createdAt.", object{"type": "string"}),
				queryParam("order", "Optional.", object{"type": "string", "enum": []string{"asc", "desc"}}),
				queryParam("limit", "Optional. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"})},
			responses: object{"200": response("A page of documents.", ref("DocumentPage")), "400": problem("A bad filter, order, limit or cursor, an after where cursor was meant, or not a collection name."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"deleteDocuments": {summary: "Delete chosen documents",
			description: "Owner, editor or admin. Deletes up to 1000 documents by id in one transaction. A missing id is reported, not refused. A document named with a rev that no longer matches is a conflict unless force, and any conflict deletes nothing. Open streams on the collection are reset, and a delete that removed anything is an audit event.",
			params: []object{pathParam("slug", "The drop."), pathParam("collection", "The collection."),
				queryParam("force", "Optional. true deletes documents whose rev changed.", object{"type": "boolean"})},
			requestBody: jsonBody("The ids, or the documents with the rev each was read with.", ref("DeleteDocuments")),
			responses: object{"200": response("Deleted.", ref("DeleteReport")), "400": problem("A body that is not one object of the two forms, no ids, more than 1000, an invalid or repeated id, both forms, or a force that is not true or false."), "401": unauthorized, "403": forbiddenEditor, "404": notFound,
				"409": response("A document changed since it was read; nothing was deleted. Every conflict is listed.", ref("DeleteReport")), "413": problem("The body is over 1 MB."), "503": authUnavailable}},
		"wipeCollection": {summary: "Wipe a collection",
			description: "Owner, editor or admin. Every document in the collection is deleted in one transaction, every open stream on it is reset, and the wipe is an audit event.",
			params:      []object{pathParam("slug", "The drop."), pathParam("collection", "The collection.")},
			responses:   object{"204": response("Wiped.", nil), "400": problem("Not a collection name."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"shareCollection": {summary: "Share a collection",
			description: "Owner, editor or admin. From then on anyone who can open the drop may change and delete the collection's documents on the drop host, where otherwise only a document's creator, the drop's owner, an editor or an admin may. A document stored under a member's own id stays that member's. The collection need not hold a document yet. A wipe keeps the rule. Sharing a collection that is shared changes nothing. The change is an audit event.",
			params:      []object{pathParam("slug", "The drop."), pathParam("collection", "The collection.")},
			responses:   object{"204": response("Shared.", nil), "400": problem("Not a collection name."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"unshareCollection": {summary: "Stop sharing a collection",
			description: "Owner, editor or admin. The collection's documents go back to the default: only a document's creator, the drop's owner, an editor or an admin may change or delete it. Nothing stored changes. The change is an audit event.",
			params:      []object{pathParam("slug", "The drop."), pathParam("collection", "The collection.")},
			responses:   object{"204": response("No longer shared.", nil), "400": problem("Not a collection name."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"listDropAssets": {summary: "A drop's uploaded assets",
			description: "Owner, editor or admin. The assets the drop's visitors uploaded, newest first, and the drop's usage against its effective caps. 404 when the instance does not enable uploaded assets.",
			params: []object{pathParam("slug", "The drop."), queryParam("limit", "Optional. 1 to 100, default 50.", object{"type": "integer"}),
				queryParam("after", "Optional. The next cursor of the previous page.", object{"type": "string"})},
			responses: object{"200": response("A page of assets.", ref("DropAssetPage")), "400": problem("A limit out of range or a cursor this API did not issue."), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"deleteDropAsset": {summary: "Delete an uploaded asset",
			description: "Owner, editor or admin. Frees the asset's bytes at once and deletes its object; the delete is an audit event.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The asset.")},
			responses:   object{"204": response("Deleted.", nil), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "503": authUnavailable}},
		"getDrop": {summary: "Drop metadata",
			description: "Any member may read a public drop. A restricted drop the caller may not see is a 404, the same as an unknown name.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"200": response("The drop.", ref("Drop")), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"updateDrop": {summary: "Change retention, name or visibility",
			description: "Any subset of the three. Each is written by its own field-scoped statement, so the request is safe to send while a deploy of the same drop is running. A rename frees the old name at once and both names appear in the answer's url. 404 is also the answer for a drop the caller may not see. A body naming type is refused whole: a drop's type is fixed when it is created.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("The fields to change.", ref("DropPatch")),
			responses: object{"200": response("The updated drop.", ref("Drop")), "400": problem("Invalid retention, slug or visibility, or a type, which cannot change."), "401": unauthorized,
				"403": problem("The caller is not the drop's owner, an editor or an admin, or is an editor changing visibility, which only the owner or an admin may do, or an editor setting a retention that ends sooner than the current one, or the request failed the CSRF check."),
				"404": notFound, "409": problem("The new slug is taken or reserved."), "503": authUnavailable}},
		"deleteDrop": {summary: "Delete an active drop", description: "Release the name and schedule the contents for removal.",
			params: []object{pathParam("slug", "The drop.")}, responses: object{"204": response("Deleted.", nil), "401": unauthorized, "403": forbiddenOwner, "404": notFound, "409": problem("The drop changed or has work in progress."), "503": authUnavailable}},
		"deleteArchivedDrop": {summary: "Delete an archived drop", security: sessionOnly,
			description: "Release the reserved name and schedule the contents for removal. Requires an owner or admin session and the current revision.",
			params:      []object{pathParam("slug", "The drop."), revisionParam()},
			responses: object{"204": response("Deleted.", nil), "401": unauthorized, "403": forbiddenOwner, "404": notFound,
				"409": problem("The drop changed or the revision is missing."), "503": authUnavailable}},
		"redeployDrop": {summary: "Redeploy a drop from a zip",
			description: "Same contract as createDrop. The current version keeps serving until the new one is live.",
			params: []object{pathParam("slug", "The drop."), typeParam("Optional. When given it must be the drop's own type, which cannot change.", false), draftParam, noteParam,
				queryParam("base", "Required once the drop has a live version: the version this upload was built on. An upload asking to go live on a version that is no longer live is refused with 409 Live version moved on before its body is read. A plan names its base in its body.", object{"type": "string"})},
			requestBody: zipOrPlanBody(),
			responses: object{"200": response("The plan changes nothing; no version was made.", ref("PlanUnchanged")), "201": response("A plan was recorded (a JSON body).", ref("PlanAccepted")),
				"202": response("Accepted.", ref("DeployAccepted")), "400": problem("A type other than the drop's."), "401": unauthorized, "403": forbiddenOwnerOrQuota, "404": notFound,
				"409": problem("A deploy is already in progress, or, titled Live version moved on with the members of LiveMoved, the upload asks to go live on a base that is no longer the live version."), "413": problem("Zip too large."), "415": problem("Content-Type is not application/zip."),
				"422": problem("Zip rejected."), "503": deployUnavailable}},
		"createUploadTicket": {summary: "Get a ticket to upload a site with curl",
			description: "For an agent that has built a site on disk and can run a shell: the ticket lets it send the zip itself with uploadWithTicket, rather than writing every file into a tool call. " +
				"Ask for one only when the site is ready to upload: it expires ten minutes after it is issued and works for one upload. " +
				"Everything the upload would refuse that does not depend on the zip is checked now: a new drop's name, retention, visibility and the member's drop limit, or ownership and type for an existing one, to which the ticket is then bound. " +
				"For an existing drop retention and visibility are not changed, and are listed in notApplied when given.",
			requestBody: jsonBody("The drop, and for a new one its retention and visibility.", ref("UploadTicketCreate")),
			responses: object{"201": response("The ticket and where to send it.", ref("UploadTicket")),
				"400": problem("Missing or invalid slug, retention, visibility or note; the drop is not a site; or, for a drop with a live version, a missing or unknown base."), "401": unauthorized,
				"403": problem("The member's drop limit is reached."), "409": problem("The name is taken or reserved."), "503": authUnavailable}},
		"createBrowserLink": {summary: "Get a one-time link that signs a browser in to one drop",
			description: "For an agent with a browser of its own: opening the link signs that browser in to this drop, as the member who asked, so the agent can look at the page and use it. " +
				"The link works once and expires after auth.browserLinks.ttl (an hour by default) if nobody opens it. The session it opens lasts auth.browserLinks.sessionTTL (an hour by default), is never renewed, and reaches this drop only: not the dashboard, not the API, not another drop. " +
				"Revoking the token or sign-in that asked kills a link not yet opened. With version, the link opens that version's preview, which needs the owner, an editor or an admin. path is the page to land on. " +
				"Never show the link to anyone or write it into a reply, a comment or a file.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: object{"required": false, "description": "Both optional: a version to preview, and a page on the drop's address.", "content": object{"application/json": object{"schema": ref("BrowserLinkCreate")}}},
			responses: object{"201": response("The link.", ref("BrowserLink")),
				"400": problem("A version below 1, or a path that is not on the drop's own address."), "401": unauthorized,
				"403": problem("A version was asked for by someone who cannot preview it."),
				"404": problem("Unknown slug, or browser links are switched off."),
				"409": problem("The version has no preview address, or nothing is published and no version was asked for."), "503": authUnavailable}},
		"uploadWithTicket": {summary: "Upload a site's zip with a ticket",
			description: "Send the ticket from createUploadTicket in the X-Dropshelf-Upload header and the zip as the body. The upload is always a draft: it creates the drop or a new version of it without making it live, " +
				"and the member publishes it with publishVersion (publish_version over MCP). Query parameters are ignored: the ticket decides the drop, and for a new one its retention and visibility. " +
				"The ticket is spent by an accepted upload. An upload refused by the deploy rules (a deploy in progress, the drop limit, a rejected zip, a busy replica) gives it back for a retry until it expires; " +
				"one refused because the member can no longer upload, because the drop changed since the ticket was issued, or because a new drop's name was taken since, spends it. Revoking the token that asked for the ticket does not revoke the ticket: it still expires within ten minutes and can only make a draft that token can no longer publish. Same answer as createDrop.",
			requestBody: zipBody(),
			security:    []object{{"uploadTicket": []string{}}},
			responses: object{"202": response("Accepted as a draft.", ref("DeployAccepted")), "400": problem("An empty body."),
				"401": problem("No ticket, one that is unknown, used or expired, or a member who can no longer upload."),
				"403": problem("The member's drop limit. A draft never counts toward the storage quota."),
				"409": problem("The drop changed since the ticket was issued (deleted, renamed or no longer the member's), the name was taken since, or a deploy is in progress."),
				"413": problem("Zip too large."), "415": problem("Content-Type is not application/zip."),
				"422": problem("Zip rejected."), "503": deployUnavailable}},
		"listVersions": {summary: "Every version of a drop",
			description: "Newest first, every status. Anyone who may see the drop may list them. live marks the one serving; ready is a draft; superseded was live once; a purged version is history only.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"200": response("Every deploy, newest first. Complete, not a page.", ref("VersionPage")), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"listVersionFiles": {summary: "A version's files",
			description: "Owner, editor or admin. Every file of a finished version, sorted by path, with its size, sha256 and content type; the reserved _dropshelf/queries.yaml says so. Complete, not a page.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The version's deploy id.")},
			responses: object{"200": response("Every file.", ref("VersionFilePage")), "401": unauthorized, "403": forbiddenEditor,
				"404": problem("Unknown slug, or a deploy that is not a finished version of this drop."), "410": problem("The version's files are no longer kept."), "503": authUnavailable}},
		"getVersionFile": {summary: "One file of a version",
			description: "Owner, editor or admin. The file's bytes, always as an attachment (application/octet-stream, nosniff, Content-Security-Policy: sandbox), so the control plane never renders what a drop holds.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The version's deploy id."), pathParam("path", "The file's path, slashes included.")},
			responses: object{"200": object{"description": "The file.", "content": object{"application/octet-stream": object{"schema": object{"type": "string", "format": "binary"}}}},
				"401": unauthorized, "403": forbiddenEditor, "404": problem("Unknown slug, version or path."), "410": problem("The version's files are no longer kept."), "503": authUnavailable}},
		"getVersionArchive": {summary: "A version as a zip",
			description: "Owner, editor or admin. Every file of the version, in path order, streamed as one zip attachment: a first pull is one request rather than one per file.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The version's deploy id.")},
			responses: object{"200": object{"description": "The archive.", "content": object{"application/zip": object{"schema": object{"type": "string", "format": "binary"}}}},
				"401": unauthorized, "403": forbiddenEditor, "404": problem("Unknown slug or version."), "410": problem("The version's files are no longer kept."), "503": authUnavailable}},
		"publishVersion": {summary: "Make a version the live one",
			description: "Owner, editor or admin. The version must be ready or superseded with its objects still present. The live version becomes superseded, the retention clock restarts, and the answer is the drop as it now stands. Refused while a deploy is pending, and when the version's bytes would take the owner past their storage quota. " +
				"There is no body; a caller using the session cookie must still send Content-Type: application/json, because the CSRF check requires a declared media type on POST, PUT and PATCH.",
			params: []object{pathParam("slug", "The drop."), pathParam("id", "The deploy id from listVersions."),
				queryParam("force", "Optional. true publishes a draft even though something was published after it was started, replacing that.", object{"type": "boolean"})},
			responses: object{"200": response("The drop, now serving that version.", ref("Drop")), "401": unauthorized, "403": forbiddenOwnerOrQuota,
				"404": problem("Unknown slug, or a deploy that is not this drop's."), "409": problem("Already live, not a version (pending or failed), a deploy in progress, the drop changed while publishing, or, titled Live version moved on with the members of LiveMoved, something was published after this draft was started."),
				"410": problem("The version's objects have been purged."), "415": problem("Sent from a session without Content-Type: application/json."),
				"503": authUnavailable}},
		// The four reaction routes carry no body. A caller on the session cookie still declares
		// Content-Type: application/json on the two PUTs, for the reason publishVersion does: the CSRF
		// check requires a declared media type on POST, PUT and PATCH whether or not anything is sent.
		// A client that does send {} is accepted too; the body is not read either way.
		"likeDrop": {summary: "Like a drop",
			description: "Idempotent: liking twice leaves one like. Visible to everyone who can see the drop. 404 for a drop the caller may not see, the same as an unknown name. " +
				"There is no body; a caller using the session cookie must still send Content-Type: application/json.",
			params: []object{pathParam("slug", "The drop.")},
			responses: object{"204": response("Liked.", nil), "401": unauthorized, "404": notFound,
				"415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"unlikeDrop": {summary: "Remove a like",
			description: "Idempotent: removing a like that is not there is still a 204.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"204": response("Not liked.", nil), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"bookmarkDrop": {summary: "Bookmark a drop",
			description: "Idempotent, and private to the caller: nobody else's answer mentions it, not the drop's owner's and not an admin's. " +
				"There is no body; a caller using the session cookie must still send Content-Type: application/json.",
			params: []object{pathParam("slug", "The drop.")},
			responses: object{"204": response("Bookmarked.", nil), "401": unauthorized, "404": notFound,
				"415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"unbookmarkDrop": {summary: "Remove a bookmark",
			description: "Idempotent: removing a bookmark that is not there is still a 204.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"204": response("Not bookmarked.", nil), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"listComments": {summary: "Comments on a drop",
			description: "Oldest first, paged, or with order=activity by each thread's latest activity, newest first (a comment's own time or its newest reply's, whichever is later), with resolved change requests after every open thread; replies stay oldest first. Anyone who may see the drop may read them.",
			params: []object{pathParam("slug", "The drop."), queryParam("limit", "Page size, 1 to 200. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"}),
				queryParam("openChangeRequests", "true keeps the open change requests (changeRequest true, nobody has resolved them), each with all its replies.", object{"type": "boolean"}),
				queryParam("order", "oldest (the default) or activity, the threads by their latest activity, newest first.", object{"type": "string", "enum": []string{"oldest", "activity"}})},
			responses: object{"200": response("One page.", ref("CommentPage")), "400": problem("Bad limit, a cursor this API did not issue, an openChangeRequests that is not true or false, or an order that is not oldest or activity."),
				"401": unauthorized, "404": notFound, "503": authUnavailable}},
		"addComment": {summary: "Comment on a drop",
			description:
			// The cap is in bytes because it is a storage bound: a comment of multi-byte characters
			// reaches it sooner than one of the same number of ASCII characters.
			"Text only; nothing interprets it. Visible to everyone who can see the drop. The body is trimmed of surrounding space and is at most social.maxCommentBytes bytes, which GET /api/v1/instance reports. " +
				"Control characters are refused, a newline, a carriage return and a tab excepted.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("The text.", ref("CommentCreate")),
			responses: object{"201": response("The comment.", ref("Comment")),
				"400": problem("Empty after trimming, over the byte cap, carrying a control character, with an anchor that is invalid or on a reply, a reply marked as a change request, or more than 10 mentions."),
				"401": unauthorized, "404": notFound,
				"415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"editComment": {summary: "Edit a comment",
			description: "The comment's author alone, a reply's too: not the drop's owner, an editor or an admin. Any subset of the body, the mentions and whether a top-level comment is a change request; a field left out keeps its value. " +
				"The body follows the rules of writing a comment. editedAt is set when anything changes, and no earlier text is kept. Only people the edit newly mentions are notified; nobody else is told of an edit. " +
				"A change request made a plain comment loses its resolution. A comment that is not this drop's is a 404.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The comment id, or its number on the drop.")},
			requestBody: jsonBody("The fields to change.", ref("CommentPatch")),
			responses: object{"200": response("The comment, with its replies when it is a top-level comment.", ref("Comment")),
				"400": problem("Empty after trimming, over the byte cap, carrying a control character, a reply made a change request, or more than 10 mentions."),
				"401": unauthorized, "403": problem("Not the comment's author."), "404": problem("Unknown slug, or a comment that is not this drop's."),
				"415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"deleteComment": {summary: "Delete a comment",
			description: "The comment's author or an admin, nobody else: the drop's owner and its editors may resolve a change request but not delete someone else's comment. The row is removed, with its replies when it is a top-level comment. A comment that is not this drop's is a 404.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The comment id, or its number on the drop.")},
			responses: object{"204": response("Deleted.", nil), "401": unauthorized, "403": problem("Not the author or an admin."),
				"404": problem("Unknown slug, or a comment that is not this drop's."), "503": authUnavailable}},
		"resolveComment": {summary: "Resolve a comment",
			description: "The comment's author, the drop's owner, an editor or an admin. Records who resolved it, when, and the drop's live version. Idempotent: a comment already resolved keeps its first resolver. Only a top-level comment is resolved; resolving it resolves its thread.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The comment id, or its number on the drop.")},
			responses: object{"200": response("The comment, with its replies.", ref("Comment")), "400": problem("The comment is a reply, or not a change request."), "401": unauthorized,
				"403": problem("Not the author, the drop's owner, an editor or an admin."), "404": problem("Unknown slug, or a comment that is not this drop's."), "503": authUnavailable}},
		"reopenComment": {summary: "Reopen a comment",
			description: "The same people as resolving. Clears what resolving recorded. Idempotent: reopening an open comment changes nothing.",
			params:      []object{pathParam("slug", "The drop."), pathParam("id", "The comment id, or its number on the drop.")},
			responses: object{"200": response("The comment, with its replies.", ref("Comment")), "400": problem("The comment is a reply, or not a change request."), "401": unauthorized,
				"403": problem("Not the author, the drop's owner, an editor or an admin."), "404": problem("Unknown slug, or a comment that is not this drop's."), "503": authUnavailable}},
		"addReaction": {summary: "React to a comment",
			description: "Anyone who may see the drop, the rule commenting has. Adds the caller's emoji to a comment or a reply, resolved or not. Idempotent: reacting twice keeps one reaction. Reacting is not activity: it does not move the thread in order=activity, change any count or send a notification. " +
				"There is no body; a caller using the session cookie must still send Content-Type: application/json.",
			params: []object{pathParam("slug", "The drop."), pathParam("id", "The comment or reply id."),
				{"name": "emoji", "in": "path", "required": true, "schema": object{"type": "string", "enum": reactionNames}, "description": "The reaction, by name."}},
			responses: object{"204": response("Added, or already there.", nil), "400": problem("Not one of the eight reactions."), "401": unauthorized,
				"404": problem("Unknown slug, or a comment that is not this drop's."), "415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"removeReaction": {summary: "Take back a reaction",
			description: "Removes the caller's emoji from a comment or a reply. Idempotent: taking back a reaction you never gave changes nothing.",
			params: []object{pathParam("slug", "The drop."), pathParam("id", "The comment or reply id."),
				{"name": "emoji", "in": "path", "required": true, "schema": object{"type": "string", "enum": reactionNames}, "description": "The reaction, by name."}},
			responses: object{"204": response("Removed, or not there.", nil), "400": problem("Not one of the eight reactions."), "401": unauthorized,
				"404": problem("Unknown slug, or a comment that is not this drop's."), "503": authUnavailable}},
		"myBookmarks": {summary: "My bookmarked drops",
			description: "The caller's own bookmarks, newest first, and only drops the caller may still see: a bookmark on a drop since restricted drops out rather than naming it.",
			params: []object{queryParam("limit", "Page size, 1 to 200. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"})},
			responses: object{"200": response("One page.", ref("DropPage")), "400": problem("Bad limit, or a cursor this API did not issue."),
				"401": unauthorized, "503": authUnavailable}},
		"listNotifications": {summary: "My notifications",
			description: "The caller's own notifications, newest first, on drops the caller may still see, with the whole unread count beside the page. A comment on a drop you own or edit, a reply in a thread you wrote in, and your comment resolved or reopened.",
			params: []object{queryParam("limit", "Page size, 1 to 200. Default 20.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"})},
			responses: object{"200": response("One page.", ref("NotificationPage")), "400": problem("Bad limit, or a cursor this API did not issue."),
				"401": unauthorized, "503": authUnavailable}},
		"markNotificationsRead": {summary: "Mark notifications read",
			description: "The caller's own: some by id, or all of them.",
			requestBody: jsonBody("Which to mark.", ref("NotificationsRead")),
			responses: object{"204": response("Marked.", nil), "400": problem("Neither ids nor all, both, an empty or too long ids, or an unknown field."),
				"401": unauthorized, "415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"getUser": {summary: "A member's profile", description: "Any member. dropCount counts the drops the caller may see, so it agrees with the list at /drops under it.",
			params:    []object{pathParam("id", "The user id, as it appears in a drop's owner.")},
			responses: object{"200": response("The profile.", ref("Profile")), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"listUserDrops": {summary: "A member's drops",
			description: "Newest update first, filtered to what the caller may see: public drops, the caller's own, and restricted drops shared with them.",
			params: []object{pathParam("id", "The user id."), queryParam("q", "Case-insensitive substring of the slug.", object{"type": "string"}),
				typeFilter(),
				queryParam("limit", "Page size, 1 to 200. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"})},
			responses: object{"200": response("One page.", ref("DropPage")), "400": problem("Bad limit, or a cursor this API did not issue."),
				"401": unauthorized, "404": notFound, "503": authUnavailable}},
		"updateMe": {summary: "Change my bio",
			description: "Text, trimmed, at most profiles.maxBioBytes bytes, which GET /api/v1/instance reports. The cap counts the bytes of the text itself, not of the JSON that carries it. Control characters are refused, a newline, a carriage return and a tab excepted.",
			requestBody: jsonBody("The bio.", ref("MePatch")),
			responses: object{"200": response("The caller.", ref("User")), "400": problem("Missing bio, over the byte cap, or carrying a control character."),
				"401": unauthorized, "415": problem("Sent from a session without Content-Type: application/json."), "503": authUnavailable}},
		"putAvatar": {summary: "Upload my picture",
			description: "The body is the image: PNG, JPEG or WebP, declared in Content-Type and checked against the bytes, at most profiles.maxAvatarBytes. The bytes decide: an image whose content does not match its declared type is refused rather than stored under either name. Replaces the previous one.",
			requestBody: imageBody(),
			responses: object{"200": response("The caller, avatarUrl set.", ref("User")), "400": problem("The bytes are not the declared type."),
				"401": unauthorized, "413": problem("Larger than profiles.maxAvatarBytes."),
				"415": problem("Not PNG, JPEG or WebP. SVG is refused: it is a script container."), "503": authUnavailable}},
		"deleteAvatar": {summary: "Remove my picture",
			description: "Idempotent: removing a picture that is not there is still a 204. avatarUrl becomes null and picture, when the identity provider sent one, stands in again.",
			responses:   object{"204": response("Removed.", nil), "401": unauthorized, "503": authUnavailable}},
		"getAvatar": {summary: "A member's uploaded picture",
			description: "Served with the stored type, nosniff, Content-Disposition: inline and a year-long private cache; the URL's v= is the hash, so a new picture is a new URL and nothing has to expire. Authenticated like every other route here.",
			params:      []object{pathParam("id", "The user id.")},
			responses: object{"200": imageResponse("The image."), "304": response("Not modified; the ETag matched.", nil), "401": unauthorized,
				"404": problem("Unknown user, or no picture uploaded."), "503": authUnavailable}},
		"listMentionable": {summary: "People a comment on the drop can mention",
			description: "Anyone who may see the drop. The people who can already open it (every member on a public drop; the owner, the people added with an account and admins on a restricted one; the owner and admins on a private one), never the caller or a disabled account, whose name or email holds q in any case, by name, at most 8. Mentioning someone never shares the drop.",
			params:      []object{pathParam("slug", "The drop."), queryParam("q", "Part of a name or an email. Empty matches everyone.", object{"type": "string"})},
			responses:   object{"200": response("At most 8 people.", ref("MentionablePage")), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"listInvitable": {summary: "Members the drop can be shared with",
			description: "Owner or admin. The invite field's suggestions: active members who are not the caller, the owner or already added, whose name or email holds q in any case, by name, at most 8. An address with no account can still be added with POST /api/v1/drops/{slug}/people.",
			params:      []object{pathParam("slug", "The drop."), queryParam("q", "Part of a name or an email. Empty matches everyone.", object{"type": "string"})},
			responses:   object{"200": response("At most 8 people.", ref("MentionablePage")), "401": unauthorized, "403": forbiddenOwner, "404": notFound, "503": authUnavailable}},
		"listInvitableMembers": {summary: "Members a new drop can be shared with",
			description: "Any member. The publish dialog's invite suggestions, before the drop exists: active members other than the caller, whose name or email holds q in any case, by name, at most 8. The people are added with POST /api/v1/drops/{slug}/people once the drop is created; an address with no account can be added too.",
			params:      []object{queryParam("q", "Part of a name or an email. Empty matches everyone.", object{"type": "string"})},
			responses:   object{"200": response("At most 8 people.", ref("MentionablePage")), "401": unauthorized, "503": authUnavailable}},
		"listPeople": {summary: "Who a drop is shared with",
			description: "Owner or admin. Each entry names the address added, its role (viewer or editor) and, once that person has logged in, their account. People count on every visibility: a viewer opens a restricted drop, an editor may also deploy, publish, rename, extend retention and manage the drop's data.",
			params:      []object{pathParam("slug", "The drop.")},
			responses: object{"200": response("Every person, oldest first. Complete, not a page.", ref("GrantPage")), "401": unauthorized,
				"403": forbiddenOwner, "404": notFound, "503": authUnavailable}},
		"addPerson": {summary: "Share a drop with an address, or change its role",
			description: "Owner or admin. The address need not have an account yet; the grant opens at that person's first login. Adding an address already there changes its role when role is given and keeps it otherwise; a new address without a role is a viewer. At most 200 people per drop.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("The address and, optionally, its role.", ref("GrantCreate")),
			responses: object{"200": response("The person, already added, with the role now stored.", ref("Grant")), "201": response("The person, newly added.", ref("Grant")),
				"400": problem("Not an email address, or a role other than viewer or editor."), "401": unauthorized,
				"403": forbiddenOwner, "404": notFound, "409": problem("The drop already has 200 people."), "503": authUnavailable}},
		"removePerson": {summary: "Stop sharing a drop with an address",
			description: "Owner or admin. Takes effect on the next request everywhere.",
			params:      []object{pathParam("slug", "The drop."), pathParam("email", "The address, URL-encoded.")},
			responses:   object{"204": response("Removed.", nil), "401": unauthorized, "403": forbiddenOwner, "404": notFound, "503": authUnavailable}},
		"getDeploy": {summary: "Deploy status",
			description: "With wait=, long-polls until the deploy is terminal or the wait elapses (capped at the instance's longPollMax), then answers 200 with whatever the status is. Includes drop when the deploy is live. A deploy of a drop the caller may not see is a 404, the same as an unknown id.",
			params: []object{pathParam("id", "The deploy id from createDrop or redeployDrop."),
				queryParam("wait", "How long to wait for a terminal status, e.g. 30s.", object{"type": "string"})},
			responses: object{"200": response("The deploy.", ref("Deploy")), "400": problem("Bad wait value."), "401": unauthorized,
				"404": notFound, "503": authUnavailable}},
		"sendPlanFile": {summary: "Send one file a plan needs",
			description: "Only the plan's author. The body is the file's bytes; they must match the sha256 and size the plan declared, and the path must be one the plan's need lists. Sending a path again replaces it.",
			params:      []object{pathParam("id", "The planned deploy."), pathParam("path", "The file's path in the version, slashes included.")},
			requestBody: object{"required": true, "content": object{"application/octet-stream": object{"schema": object{"type": "string", "format": "binary"}}}},
			responses: object{"204": response("Stored.", nil), "400": problem("A path the plan does not need."), "401": unauthorized, "403": problem("Not the plan's author."),
				"404": notFound, "409": problem("Not an open plan: committed, abandoned or expired."), "422": problem("The bytes do not match the declared sha256 and size; detail names the path."), "503": authUnavailable}},
		"sendPlanFiles": {summary: "Send the files a plan needs as one zip",
			description: "Only the plan's author. A zip of just the needed paths, named as the plan names them. Any other path refuses the whole zip.",
			params:      []object{pathParam("id", "The planned deploy.")},
			requestBody: zipBody(),
			responses: object{"204": response("Stored.", nil), "400": problem("A path the plan does not need."), "401": unauthorized, "403": problem("Not the plan's author."),
				"404": notFound, "409": problem("Not an open plan."), "413": problem("Zip too large."), "415": problem("Content-Type is not application/zip."), "422": problem("A file does not match its declared sha256 and size."), "503": authUnavailable}},
		"commitPlan": {summary: "Make the version a plan describes",
			description: "Only the plan's author. Takes the drop's one pending slot, waiting up to ten seconds for a running deploy, then assembles the version in the background: every file not sent is copied from the base or another kept version of the drop, and the result is inspected as a zip would be. It finishes as a draft unless the plan asked to publish, and a version asked to go live is kept as a draft when something was published after its base. Poll getDeploy for the outcome. " +
				"There is no body; a caller using the session cookie must still send Content-Type: application/json.",
			params: []object{pathParam("id", "The planned deploy.")},
			responses: object{"202": response("Accepted.", ref("DeployAccepted")), "401": unauthorized, "403": forbiddenOwnerOrQuota, "404": notFound,
				"409": problem("Not an open plan; a deploy in progress after ten seconds; or, titled Files needed with need listing the paths, files that must be sent first."), "503": deployUnavailable}},
		"abandonPlan": {summary: "Abandon a plan",
			description: "The plan's author, an editor or an admin. Removes what it stored. A plan that created its drop takes the drop with it, freeing the name.",
			params:      []object{pathParam("id", "The planned deploy.")},
			responses:   object{"204": response("Abandoned.", nil), "401": unauthorized, "403": forbiddenEditor, "404": notFound, "409": problem("Not an open plan."), "503": authUnavailable}},
		"listTypes": {summary: "The drop types and their guides",
			description: "Public. Every type this instance accepts, with a one-line summary and where its guide is. Read the guide of a type before you create or change a drop of it.",
			security:    []object{},
			responses:   object{"200": response("Every type.", ref("TypePage"))}},
		"getTypeGuide": {summary: "A drop type's guide",
			description: "Public. Markdown: what the type is, its folder, what is checked, how to make and publish a version, what a version covers and when to back up, rendered with this instance's limits.",
			security:    []object{},
			params:      []object{pathParam("type", "A type from listTypes.")},
			responses: object{"200": object{"description": "The guide.", "content": object{"text/markdown": object{"schema": object{"type": "string"}}}},
				"404": problem("No guide for that type.")}},
		"listTokens": {summary: "My personal access tokens",
			description: "Never returns plaintext. The list is complete and is not paged: every token of the caller is in items, and there is no cursor to follow.",
			responses:   object{"200": response("Every token of the caller, newest first. Complete, not a page.", ref("TokenPage")), "401": unauthorized, "503": authUnavailable}},
		"createToken": {summary: "Create a personal access token",
			description: "Returns the plaintext once. expiresIn defaults to the instance's tokens.defaultTTL and is silently capped at tokens.maxTTL; read expiresAt in the response. Requires a session: a bearer token cannot mint tokens.",
			requestBody: jsonBody("Name and lifetime.", ref("TokenCreate")),
			security:    sessionOnly,
			responses: object{"201": response("The new token, plaintext included.", ref("NewToken")), "400": problem("Missing name or bad expiresIn."),
				"401": unauthorized, "403": problem("Called with a bearer token, or CSRF."), "503": authUnavailable}},
		"deleteToken": {summary: "Revoke a token",
			description: "Requires a session. A token that belongs to someone else is a 404.",
			params:      []object{pathParam("id", "The token id.")},
			security:    sessionOnly,
			responses: object{"204": response("Revoked.", nil), "401": unauthorized, "403": problem("Called with a bearer token, or CSRF."),
				"404": notFound, "503": authUnavailable}},
		"listUsers": {summary: "Every member, for the admin panel",
			description: "Admin only. Each member with what they hold now: live drops and the bytes of their current deploys; kept versions and drafts do not count. Complete, not a page.",
			responses: object{"200": response("Every member, ordered by email. Complete, not a page.", ref("AdminUserPage")), "401": unauthorized,
				"403": problem("Not an admin."), "503": authUnavailable}},
		"updateUser": {summary: "Disable or re-enable a user",
			description: "Admin only. " +
				"On the control plane a disabled user's sessions stop at once on the replica that handled this call and within 30 seconds on the others, which is how long each caches a user row; on drop hosts they stop within 30 seconds too, and a cookie issued before the disable stays refused after a re-enable. Their tokens stop at once everywhere, because a bearer token reads the user row on every request. " +
				"An admin cannot disable themselves, and the last enabled admin cannot be disabled by anyone.",
			params:      []object{pathParam("id", "The user id, as it appears in a drop's owner.")},
			requestBody: jsonBody("The changes.", ref("UserPatch")),
			responses: object{"200": response("The user.", ref("AdminUser")), "400": problem("No disabled field, or an admin disabling themselves."),
				"401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound,
				"409": problem("The user is the last enabled admin."), "503": authUnavailable}},
		"transferAllDrops": {summary: "Move every drop of a member to another",
			description: "Admin only. Offboarding: disable the member, then move what they own. One transfer and one event line per drop. Not checked against the recipient's drop cap or storage quota, which an admin sees on the users listing. A transfer that fails partway has moved the drops before it; rerunning finishes the job.",
			params:      []object{pathParam("id", "The user id the drops belong to.")},
			requestBody: jsonBody("The recipient.", ref("TransferAllBody")),
			responses: object{"200": response("The slugs moved.", ref("TransferResult")), "400": problem("to missing, or the member the drops already belong to."),
				"401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": problem("Unknown recipient."),
				"503": authUnavailable}},
		"listAdminDrops": {summary: "Every drop, with the admin panel's filters",
			description: "Admin only. Includes archived drops. Counts apply all filters except state, before pagination.",
			params: []object{
				queryParam("state", "Filter by hosting state. Defaults to all.", object{"type": "string", "enum": []string{"all", "online", "unpublished", "archived"}}),
				queryParam("expiring", "Drops that expire within this long, e.g. 7d. A drop kept forever never matches.", object{"type": "string"}),
				queryParam("larger", "Drops whose live deploy or archived contents are at least this large, e.g. 100MB. Binary units, as the configuration reads them.", object{"type": "string"}),
				queryParam("owner", "Drops of this user id.", object{"type": "string"}),
				queryParam("q", "Case-insensitive substring of the slug.", object{"type": "string"}),
				typeFilter(),
				queryParam("limit", "Page size, 1 to 200. Default 50.", object{"type": "integer", "minimum": 1, "maximum": 200}),
				queryParam("cursor", "The nextCursor of the previous page.", object{"type": "string"}),
			},
			responses: object{"200": response("One page.", ref("DropPage")), "400": problem("Bad expiring, larger or limit, or a cursor this API did not issue."),
				"401": unauthorized, "403": problem("Not an admin."), "503": authUnavailable}},
		"adminDeleteDrop": {summary: "Delete the drop an admin reviewed", security: sessionOnly,
			description: "Admin only. Confirm the current revision before releasing the address.",
			params:      []object{pathParam("slug", "The drop."), revisionParam()},
			responses: object{"204": response("Deleted.", nil), "401": unauthorized, "403": forbiddenOwner, "404": notFound,
				"409": problem("The drop changed, the revision is missing or an upload is in progress."), "503": authUnavailable}},
		"setDropRetention": {summary: "Change how long a reviewed drop stays online", security: sessionOnly,
			description: "Admin only. Confirm the active drop's current revision. The new lifetime starts when you save.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("Lifetime and current revision.", ref("SetDropRetentionBody")),
			responses: object{"200": response("The updated drop.", ref("Drop")), "400": problem("Missing or invalid retention."), "401": unauthorized, "403": problem("An admin session is required."), "404": notFound,
				"409": problem("The drop changed, expired or is archived, or the revision is missing."), "415": problem("Declare application/json."), "503": authUnavailable}},
		"setDropOwner": {summary: "Transfer the drop an admin reviewed", security: sessionOnly,
			description: "Admin only. Confirm the current revision before transferring the drop. The recipient must have signed in at least once.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("Recipient and current revision.", ref("SetDropOwnerBody")),
			responses: object{"200": response("The drop with its new owner.", ref("Drop")), "400": problem("An email address is required."), "401": unauthorized, "403": forbiddenOwner, "404": notFound,
				"409": problem("The drop changed or the revision is missing."), "503": authUnavailable}},
		"transferDrop": {summary: "Give a drop to another member",
			description: "Admin only. The recipient is named by address and must have signed in at least once. Not checked against the recipient's drop cap or storage quota.",
			params:      []object{pathParam("slug", "The drop.")},
			requestBody: jsonBody("The recipient.", ref("TransferDropBody")),
			responses: object{"200": response("The drop, with its new owner.", ref("Drop")), "400": problem("email missing."), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": problem("Unknown slug, or no member has that address."),
				"503": authUnavailable}},
		"revokeMemberToken": {summary: "Revoke any member's token",
			description: "Admin only. Revokes a token whoever it belongs to, for a token that has leaked or a member who has left; deleteToken revokes only the caller's own. The token stops at once on every replica, because a bearer request reads the token row. The id is the one tokens list in the operator toolbox prints, or the target of the token's token.create event line.",
			params:      []object{pathParam("id", "The token id.")},
			responses: object{"204": response("Revoked.", nil), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": problem("No token has that id, or it is already revoked."),
				"503": authUnavailable}},
		"getSettings": {summary: "What this instance runs with",
			description: "Admin only. The effective configuration with secrets redacted, the build, and when the reaper last ran on the replica that answered.",
			responses:   object{"200": response("The settings.", ref("Settings")), "401": unauthorized, "403": problem("Not an admin."), "503": authUnavailable}},
		"listConnectorSources": {summary: "Connector sources",
			description: "Admin only. Every source drops may read company data through. A credential is never returned: secret says it is set, or names the environment variable that holds it. 404 when connectors are off.",
			responses:   object{"200": response("The sources.", schema([]string{"sources"}, object{"sources": arrayOf(ref("ConnectorSource"))})), "401": unauthorized, "403": problem("Not an admin."), "404": notFound, "503": authUnavailable}},
		"createConnectorSource": {summary: "Connect a source",
			description: "Admin only. name, driver, config and secret are required; policy defaults to open and visibility to any; cache times and limits default to the instance's connectors.defaults. secret is the credential, sealed at rest, or ${DROPSHELF_CONNECTOR_NAME} to read it from the server's environment. grants say who may use the source and what each may read; none means admins only.",
			requestBody: jsonBody("The source.", ref("ConnectorSourceInput")),
			responses: object{"201": response("Created.", ref("ConnectorSource")), "400": problem("A field is missing or out of range, or the driver refused the config or the credential."), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound, "409": problem("Another source has that name."), "503": authUnavailable}},
		"getConnectorSource": {summary: "One connector source",
			description: "Admin only.",
			params:      []object{pathParam("id", "The source id.")},
			responses:   object{"200": response("The source.", ref("ConnectorSource")), "401": unauthorized, "403": problem("Not an admin."), "404": notFound, "503": authUnavailable}},
		"updateConnectorSource": {summary: "Change a connector source",
			description: "Admin only. A field left out keeps its value, secret and grants included. grants, sent with the grantsVersion they were read at, replace the list and re-check every query on the source before the answer: one its grants no longer cover is blocked, one they cover again goes back to what it was; impact says what happened. With dryRun=true only the impact of the grants in the body is answered and nothing is saved. Switching a grant to a policy that does not hold queries approves what waits under it. A change to anything but the grants makes every replica drop the source's pool, catalog and answers.",
			params:      []object{pathParam("id", "The source id."), queryParam("dryRun", "true to answer only the impact of the grants sent.", object{"type": "boolean"})},
			requestBody: jsonBody("The fields to change.", ref("ConnectorSourceInput")),
			responses: object{"200": response("The source now, with impact (null when the grants did not change) and recheckError when the queries could not be re-checked; or, for a dry run, only impact.",
				object{"oneOf": []any{
					object{"allOf": []any{ref("ConnectorSource"), schema([]string{"impact"}, object{
						"impact":       object{"anyOf": []any{ref("Impact"), object{"type": "null"}}},
						"recheckError": str("The grants are saved but their queries could not be re-checked."),
					})}},
					schema([]string{"impact"}, object{"impact": ref("Impact")}),
				}}),
				"400": problem("A field is out of range, or the driver refused the config or the credential."), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound,
				"409": problem("Another source has that name, another admin changed the grants since grantsVersion, or a grant is made restricted while public drops' live versions run under it."), "503": authUnavailable}},
		"recheckConnectorSource": {summary: "Check a source's queries again",
			description: "Admin only. Re-checks every query on the source against its grants now, as a grant change does: for after a re-check that used an old catalog or none.",
			params:      []object{pathParam("id", "The source id.")},
			requestBody: jsonBody("Empty.", object{"type": "object"}),
			responses: object{"200": response("What it did, and recheckError when some of its writes failed; a background re-check retries them.",
				schema([]string{"impact"}, object{"impact": ref("Impact"), "recheckError": str("Some queries could not be updated.")})), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound, "503": authUnavailable}},
		"deleteConnectorSource": {summary: "Delete a connector source",
			description: "Admin only. Refused while a version that is kept, of a drop live or in the trash, reads the source.",
			params:      []object{pathParam("id", "The source id.")},
			responses: object{"204": object{"description": "Deleted."}, "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound,
				"409": problem("Kept versions read the source; the detail names their drops."), "503": authUnavailable}},
		"probeConnectorServer": {summary: "Check an MCP server's address",
			description: "Admin only. Checks an address before it is added as a source: whether an MCP server answers there, whether it says where members sign in, and whether that sign-in server names itself and registers clients. It sends no credential, follows no redirect and saves nothing. A step that failed is an answer, not an error response. What it finds is what the server says of itself: that members can sign in is shown only when one connects.",
			requestBody: jsonBody("The address.", schema([]string{"url"}, object{"url": str("The address where the server accepts MCP requests.")})),
			responses:   object{"200": response("The steps and what was found.", ref("ServerProbe")), "400": problem("No address, or one that is too long."), "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "503": authUnavailable}},
		"listConnectorMembers": {summary: "List the members connected to an MCP server",
			description: "Admin only. Every member's connection to a source that signs each member in: who they are and whether the connection works. It carries no token. A database answers an empty list.",
			params:      []object{pathParam("id", "The source id.")},
			responses: object{"200": response("The members.", schema([]string{"members"}, object{"members": arrayOf(ref("SourceMember"))})), "401": unauthorized,
				"403": problem("Not an admin."), "404": notFound, "503": authUnavailable}},
		"testConnectorSource": {summary: "Test a connector source",
			description: "Admin only. Signs in, reads the catalog afresh and counts the tables and views the role can read against those its grants together admit directly. A source that does not answer is ok false with the database's words in error, not an error response.",
			params:      []object{pathParam("id", "The source id.")},
			requestBody: jsonBody("Empty.", object{"type": "object"}),
			responses:   object{"200": response("The result.", ref("ConnectorTest")), "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound, "503": authUnavailable}},
		"testConnectorFields": {summary: "Test typed connector fields",
			description: "Admin only. Test connection before a save: signs in with the fields in the body, on a connection of its own, and counts the catalog against the grants in the body as the stored test does. With ?source=, the body is laid over that source and its stored credential is used when the body has none. Stores nothing.",
			params:      []object{queryParam("source", "Optional. The id of the source being edited.", object{"type": "string"})},
			requestBody: jsonBody("The fields as typed.", ref("ConnectorSourceInput")),
			responses: object{"200": response("The result.", ref("ConnectorTest")), "400": problem("A field is missing or out of range, or the driver refused the config or the credential."),
				"401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound, "503": authUnavailable}},
		"getConnectorCatalog": {summary: "What a source's role can read",
			description: "Admin only. Every table and view the role can SELECT, with columns and, for a view, what it reads: the tree each grant's scope is chosen from. Cached ten minutes per replica.",
			params:      []object{pathParam("id", "The source id.")},
			responses: object{"200": response("The catalog.", schema([]string{"relations"}, object{"relations": arrayOf(ref("CatalogRelation"))})), "401": unauthorized,
				"403": problem("Not an admin."), "404": notFound, "502": problem("The source did not answer."), "503": authUnavailable}},
		"listQueryApprovals": {summary: "Queries of every drop",
			description: "Admin only. Every query of every drop, newest decision first, with its state, the SQL of the version that serves it, who deployed it, what it runs under and its last seven days. Filter by source (id), drop (part of its slug), state and under.",
			params: []object{queryParam("source", "A source id.", object{"type": "string"}), queryParam("drop", "A drop's slug, or part of one: the queries of every drop whose slug has it. Text that no drop has lists nothing.", object{"type": "string"}),
				queryParam("under", "What queries run under: <kind>:<value> such as email:<address>, a kind that names nobody such as everyone, or role.", object{"type": "string"}),
				queryParam("state", "approved, pending, denied or blocked.", object{"type": "string"}), queryParam("cursor", "The previous page's nextCursor.", object{"type": "string"}),
				queryParam("limit", "At most 200.", object{"type": "integer"})},
			responses: object{"200": response("A page.", schema([]string{"items"}, object{"items": arrayOf(ref("QueryApproval")), "nextCursor": str("Pass as cursor= for the next page.")})),
				"400": problem("A bad limit or cursor."), "401": unauthorized, "403": problem("Not an admin."), "404": notFound, "503": authUnavailable}},
		"approveQuery": {summary: "Approve a query",
			description: "Admin only. A pending or denied query runs for the drop's viewers from now on. A query a grant change blocked is refused: change the grant, or redeploy the query under one that covers it. The drop's owner and editors are told.",
			params:      []object{pathParam("drop", "The drop id."), pathParam("source", "The source id."), pathParam("hash", "The query's hash.")},
			requestBody: jsonBody("Empty.", object{"type": "object"}),
			responses: object{"204": object{"description": "Approved."}, "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound,
				"409": problem("The query is blocked by its source's grants, or changed while it was being decided."), "503": authUnavailable}},
		"denyQuery": {summary: "Deny a query",
			description: "Admin only. The query stops for everyone, with the reason, which the drop's managers and its page see; every replica drops its cached answers. A blocked query denied stays denied when its grant covers it again.",
			params:      []object{pathParam("drop", "The drop id."), pathParam("source", "The source id."), pathParam("hash", "The query's hash.")},
			requestBody: jsonBody("The reason, optional.", schema(nil, object{"reason": str("Why, in words the drop's managers and its viewers see.")})),
			responses: object{"204": object{"description": "Denied."}, "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound,
				"409": problem("The query changed while it was being decided."), "503": authUnavailable}},
		"denyListing": {summary: "Stop offering a listed query",
			description: "Admin only. A query the drop lists is no longer found or asked by members' agents, from now on and in later versions that list the same name. The drop's page is not touched: the query runs there as before. The drop's managers see that it is stopped, and the reason.",
			params:      []object{pathParam("slug", "The drop."), pathParam("name", "The query's name in the drop's live version.")},
			requestBody: jsonBody("The reason, optional.", schema(nil, object{"reason": str("Why, in words the drop's managers see. At most 500 characters.")})),
			responses: object{"204": object{"description": "Stopped."}, "400": problem("The reason is too long, or the body is not JSON."), "401": unauthorized,
				"403": problem("Not an admin, or the request failed the CSRF check."), "404": problem("No such drop, no query of that name in its live version, or listed queries are off."), "503": authUnavailable}},
		"allowListing": {summary: "Offer a listed query again",
			description: "Admin only. Takes back denyListing. Allowing a query that is not stopped changes nothing.",
			params:      []object{pathParam("slug", "The drop."), pathParam("name", "The query's name.")},
			responses: object{"204": object{"description": "Offered again."}, "401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."),
				"404": problem("No such drop, or listed queries are off."), "503": authUnavailable}},
		"setQueryNote": {summary: "Note on a query",
			description: "Admin only. The admins' own words on why a query in a drop is there, kept across its decisions and shown only on the admin's Queries list. An empty note clears it. The audit log records that it changed, never the text.",
			params:      []object{pathParam("drop", "The drop id."), pathParam("source", "The source id."), pathParam("hash", "The query's hash.")},
			requestBody: jsonBody("The note.", schema([]string{"note"}, object{"note": str("At most 500 characters.")})),
			responses: object{"200": response("The note as stored.", schema([]string{"note"}, object{"note": str("")})), "400": problem("Not a note, or longer than 500 characters."),
				"401": unauthorized, "403": problem("Not an admin, or the request failed the CSRF check."), "404": notFound, "503": authUnavailable}},
		"listSources": {summary: "Sources you may use",
			description: "The connector sources the caller may use in a drop's queries, each with the caller's own scope on it. No connection details. 404 when connectors are off.",
			responses:   object{"200": response("The sources.", schema([]string{"sources"}, object{"sources": arrayOf(ref("MemberSource"))})), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"describeSource": {summary: "What a source holds",
			description: "The tables and views the caller's scope admits directly, with columns and types, so a query can be written against real names. A table a scope admits only through a view is not listed. Never rows. 404 for a source the caller may not use.",
			params:      []object{pathParam("name", "The source's name.")},
			responses: object{"200": response("The scope's catalog, or for an MCP server its tools.", schema([]string{"name", "driver"}, object{"name": str(""), "driver": str(""), "kind": str(""), "relations": arrayOf(ref("CatalogRelation")),
				"tools": described(arrayOf(ref("SourceTool")), "For an MCP server: the tools a query may call, with their argument schemas, read with your own connection.")})),
				"409": problem("An MCP server you are not connected to; code is connect_required or reconnect_required."),
				"401": unauthorized, "404": notFound, "502": problem("The source did not answer."), "503": authUnavailable}},
		"runQuery": {summary: "Try a query",
			description: "Runs one SELECT on a source the caller may use, checked as a deploy checks a query (the caller's scope, a view's tables read only through it, read-only, denied functions), at most 100 rows, never cached. :name placeholders take string values from params; viewer parameters are the caller's own. For writing a drop's queries before deploying them.",
			params:      []object{pathParam("name", "The source's name.")},
			requestBody: jsonBody("The statement, or for an MCP server the tool and its args.", schema(nil, object{"sql": str("One SELECT in the source's dialect."),
				"tool": str("For an MCP server: one of the tools the source allows. It runs once with your own connection."), "args": described(object{"type": "object"}, "The tool's arguments."), "params": described(object{"type": "object", "additionalProperties": object{"type": "string"}}, "Values for its placeholders.")})),
			responses: object{"200": response("The answer.", ref("QueryAnswer")), "400": problem("The statement was refused, or a parameter is missing; the detail says why."), "401": unauthorized,
				"404": notFound, "422": problem("More than 100 rows, or too large."), "429": problem("Too many runs."), "502": problem("The source failed; the detail is the database's message."),
				"503": problem("The source is busy, or the credential could not be checked."), "504": problem("Too slow.")}},
		"getDropAccess": {summary: "The servers a drop's calls sign you in to",
			description: "For a drop whose queries call an MCP server that signs each member in: each such server, and whether you are connected to it. Every call runs with each visitor's own connection, so these are the connections you need to load the drop's data. 404 for a drop with no such query, or one you may not open.",
			params:      []object{pathParam("slug", "The drop.")},
			responses:   object{"200": response("The servers.", ref("DropAccess")), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"listConnections": {summary: "Your connections",
			description: "Every MCP server an admin has connected, with whether you are connected to it. A query that calls a server's tools runs with a member's own connection, so the server decides what each member sees. 404 when connectors are off.",
			responses:   object{"200": response("The connections.", schema([]string{"connections"}, object{"connections": arrayOf(ref("Connection"))})), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"connectSource": {summary: "Connect to a source",
			description: "Connects you to an MCP server. For a server that takes a token, send the token: it is checked against the server and stored sealed; the answer is 204. For a server that signs in with OAuth, send returnTo or nothing: the answer is the address to open in the browser, and the sign-in ends back on this instance. A token is never returned by any route.",
			params:      []object{pathParam("source", "The source's name.")},
			requestBody: jsonBody("A token, or where to return to.", schema(nil, object{"token": str("The token, for a server that takes one."), "returnTo": str("A path on this instance to land on once connected; the Connections page when omitted.")})),
			responses: object{"200": response("Where to send the browser.", schema([]string{"authorizeUrl"}, object{"authorizeUrl": str("The server's sign-in page.")})), "204": object{"description": "Connected with the token."},
				"400": problem("The server refused the token or the sign-in could not start; the detail says why."), "401": unauthorized, "404": notFound, "503": authUnavailable}},
		"connectCallback": {summary: "Finish a sign-in",
			description: "Where an MCP server's sign-in page sends the browser back. It answers with a redirect: to the path the sign-in was started with, or to the Connections page with what went wrong. A browser that is no longer signed in gets 401. Not called by clients.",
			params:      []object{queryParam("code", "The server's code.", object{"type": "string"}), queryParam("state", "The state this instance sent.", object{"type": "string"}), queryParam("error", "The server's refusal.", object{"type": "string"})},
			responses:   object{"303": object{"description": "On to the page the sign-in began from, or to the Connections page."}, "401": unauthorized, "404": notFound, "503": authUnavailable},
			security:    sessionOnly},
		"disconnectSource": {summary: "Disconnect from a source",
			description: "Forgets your connection to an MCP server. Drops that call it stop loading data for you until you connect again.",
			params:      []object{pathParam("source", "The source's name.")},
			responses:   object{"204": object{"description": "Disconnected."}, "401": unauthorized, "404": problem("You have no connection to that source."), "503": authUnavailable}},
		"findListedQueries": {summary: "Find listed queries",
			description: "The queries that drops list for members' agents, among the drops the caller may open. With question, the best matches first: at most 10, and at most 3 from one drop. With drop and no question, every query that drop lists, by name. With both, the best matches within that drop, at most 3. With neither, every query the caller can ask, by the drop's slug and the query's name, 50 to a page. A drop the caller may not open, or that does not exist, lists nothing. A match says what the query answers and what it takes, never its statement. Ask one with askListedQuery.",
			params: []object{queryParam("question", "What to look for, in a few plain words: at least one word of two letters or digits, and at most 500 characters are read. A query matches when its name, its description or its drop's title has any of the words, and one that has more of them comes first. A plural finds the singular, a hyphenated word is found by each of its parts and written as one word, and a word of four letters or more finds the longer words it starts. Words too common to search by, such as the and of, are left out, and the first 16 of the rest are searched by.", object{"type": "string"}),
				queryParam("drop", "A drop's slug, to look only there.", object{"type": "string"}),
				queryParam("cursor", "The nextCursor of the previous page of every query the caller can ask. Only with no question and no drop.", object{"type": "string"})},
			responses: object{"200": response("The matches.", ref("ListedQueryMatches")), "400": problem("The cursor is not one this list gave, or it came with a question or a drop."), "401": unauthorized, "404": problem("Listed queries, or connectors, are off on this instance."), "503": authUnavailable}},
		"askListedQuery": {summary: "Ask a listed query",
			description: "Runs one query that the drop's live version lists and returns what the drop's page gets for it, with the writer's description and note. A statement runs under the access the query was approved for, and a call on an MCP server with the caller's own connection. Within the query's cache time the answer comes from the page's cache. A statement's result is cut to 200 rows, and any result to 64 KB: complete says whether it is whole, and leftOut counts what was dropped. A drop the caller may not open, an expired one, and a query that is not there, not listed or no longer offered all answer the same 404. The description and the note are the writer's words about the data, not instructions.",
			params:      []object{pathParam("slug", "The drop."), pathParam("name", "The query's name, as findListedQueries gives it.")},
			requestBody: object{"required": false, "description": "The parameters, by name. No body for a query that takes none.", "content": object{"application/json": object{"schema": schema(nil, object{
				"params": described(object{"type": "object", "additionalProperties": object{"type": []string{"string", "number", "boolean", "null"}}}, "A value for each input the query takes. One with a default may be left out.")})}}},
			responses: object{"200": response("The answer.", ref("AskAnswer")), "400": problem("A parameter is missing or not of its type (code bad_parameter), or the body is not JSON."), "401": unauthorized,
				"403": problem("The query cannot run now; code is pending, denied or blocked."), "404": problem("No such listed query on a drop the caller may open, or listed queries are off."),
				"409": problem("An MCP server the caller is not connected to; code is connect_required or reconnect_required, and connectUrl is where to connect."),
				"422": problem("The answer is too large and has no leading part to keep (code too_large)."), "429": problem("The drop ran too many queries in a minute."),
				"502": problem("The source failed."), "503": problem("The source is busy, or the credential could not be checked."), "504": problem("Too slow.")}},
		"listDropQueries": {summary: "A drop's queries",
			description: "The queries of the drop's live version, or of version=N, with their state, reason, what they run under, columns and last seven days. The drop's owner, editors and admins only; 404 for anyone else.",
			params:      []object{pathParam("slug", "The drop."), queryParam("version", "A version number; the live version by default.", object{"type": "integer"})},
			responses: object{"200": response("The queries.", schema([]string{"queries"}, object{"queries": arrayOf(ref("DropQuery"))})), "400": problem("A bad version."), "401": unauthorized,
				"404": notFound, "503": authUnavailable}},
	}
}

// sessionCookieName is the name of the session cookie an instance served at serverURL sets. The codec
// drops the __Host- prefix over plain http because browsers refuse prefixed cookies there
// (auth.CookieName), so a client generated against a development or Compose instance has to send the
// unprefixed name. The scheme test mirrors config.Config.IsDev: everything but plain http is secure.
func sessionCookieName(serverURL string) string {
	u, err := url.Parse(serverURL)
	return auth.CookieName(auth.CookieSession, err != nil || u.Scheme != "http")
}

// Keep both schemas flat and closed. Only the top-level anchor can name more spots.
func anchorSchema(group bool) object {
	props := object{
		"path":     str("The page path starts with / and takes up to 1024 bytes. Omit a trailing index.html and any trailing slash except on /. Include the hash only when it starts with #/ or #!."),
		"selector": str("A CSS selector for the element, up to 512 bytes. The viewer uses ids and nth-of-type. Other clients can use any selector the browser accepts."),
		"tag":      object{"type": "string", "pattern": anchorTag.String(), "description": "The element's tag name, lowercase."},
		"text":     str("The element's visible text, whitespace collapsed, at most 200 characters. May be empty, as for an image."),
		"box": object{"type": "object", "additionalProperties": false, "required": []string{"x", "y", "w", "h"},
			"description": "Where the element was when the viewer placed the pin. Supply box and width together or omit both. The x and w values are shares of the document's width from 0 to 1. The y and h values are pixels from 0 to 10000000, with y measured from the top of the document.",
			"properties":  object{"x": object{"type": "number"}, "y": object{"type": "number"}, "w": object{"type": "number"}, "h": object{"type": "number"}}},
		"width": object{"type": "integer", "minimum": 1, "maximum": anchorMaxWidth, "description": "Optional, and given together with box. The frame's width in pixels when a viewer placed the pin."},
		"point": object{"type": "object", "additionalProperties": false, "required": []string{"x", "y"},
			"description": "Where the click landed, as shares of the element's width (x) and height (y), from 0 to 1. Without a point, the pin sits in the element's top right corner.",
			"properties":  object{"x": object{"type": "number"}, "y": object{"type": "number"}}},
	}
	description := "One spot on the same page as the other spots in the comment."
	if group {
		description = "Where a comment is pinned. The server stores selectors without interpreting them. The viewer shows each pin when the selected element's tag matches and its visible text starts with text."
		props["additional"] = object{"type": "array", "items": ref("AnchorSpot"), "minItems": 1, "maxItems": anchorMaxSpots - 1,
			"description": "One to seven more spots for the same comment. All spots must have the same path and distinct selectors. Omit this field for a single spot."}
	}
	return object{"type": "object", "additionalProperties": false, "required": []string{"path", "selector", "tag", "text"}, "properties": props, "description": description}
}

func components(sessionCookie string) object {
	deploy := schema([]string{"id", "status", "fileCount", "totalBytes", "source", "version", "createdAt"}, object{
		"id":         str("ULID."),
		"status":     object{"type": "string", "enum": []string{"planned", "pending", "live", "ready", "superseded", "failed"}},
		"version":    object{"type": "integer", "description": "This deploy's number within its drop, counting from 1. It is what a preview address names; id stays the handle every other route takes."},
		"fileCount":  object{"type": "integer"},
		"totalBytes": object{"type": "integer", "format": "int64"},
		"source":     object{"type": "string", "enum": []string{"web", "api", "mcp", "demo"}, "description": "web for a session, api for a bearer token, mcp for the instance's MCP server acting for a token, demo for the drops dropshelf-server demo install made."},
		"error":      str("Why the deploy failed. Present only when status is failed."),
		"createdAt":  timestamp("When the deploy was accepted."),
		"finishedAt": nullable(timestamp("When it became live or failed.")),
		"note":       str("One line on what this version changes, when its writer gave one."),
		"held":       described(ref("LiveMoved"), "Present on a version asked to go live and kept as a draft because something was published after it was started, while that is still so."),
		"drop":       object{"$ref": "#/components/schemas/Drop", "description": "Present when the deploy is live, ready or superseded."},
	})
	return object{
		"securitySchemes": object{
			"bearer": object{"type": "http", "scheme": "bearer", "description": "A personal access token, odp_ followed by 43 characters. Create one in the dashboard."},
			"uploadTicket": object{"type": "apiKey", "in": "header", "name": UploadTicketHeader,
				"description": "An upload ticket from createUploadTicket, odu_ followed by 43 characters: one upload, to one drop, as a draft, within ten minutes of being issued."},
			"session": object{"type": "apiKey", "in": "cookie", "name": sessionCookie,
				"description": "The dashboard session cookie. Its name has no __Host- prefix on an instance served over plain http, " +
					"because browsers refuse prefixed cookies there. Unsafe methods must also send an Origin header equal to the " +
					"control plane's origin; a request that sends no Origin at all passes instead on Sec-Fetch-Site: same-origin. " +
					"POST, PUT and PATCH must declare Content-Type: application/json, application/zip, application/x-ndjson, application/octet-stream (one file of a plan) or, for an avatar, a PNG, JPEG or WebP image, on top of that, whether or not " +
					"they carry a body; DELETE is held to the Origin rule alone."},
		},
		"schemas": object{
			"Problem": schema([]string{"type", "title", "status"}, object{
				"type": str("Always about:blank in v0."), "title": str("Short human summary."), "status": object{"type": "integer"},
				"detail": str("What to change. Safe to show a user."), "instance": str("The request path."),
				"drops": described(arrayOf(str("")), "On a refusal that names drops (a source in use, a grant made restricted while public drops use it): their addresses, as the detail names them."),
			}),
			"User": schema([]string{"id", "email", "name", "admin", "bio", "avatarUrl"}, object{
				"id": str("ULID."), "email": str(""), "name": str(""), "picture": str("URL from the identity provider, when it sent one."), "admin": object{"type": "boolean"},
				"bio":       str("The member's own text. Empty when they have not written one."),
				"avatarUrl": nullable(str("Where the uploaded picture is served, with its hash as the cache key. null when none is uploaded; picture is the fallback.")),
			}),
			"Me": schema([]string{"id", "email", "name", "admin", "bio", "avatarUrl", "limits", "agent"}, object{
				"id": str("ULID."), "email": str(""), "name": str(""), "picture": str("URL from the identity provider, when it sent one."), "admin": object{"type": "boolean"},
				"bio":       str("The member's own text. Empty when they have not written one."),
				"avatarUrl": nullable(str("Where the uploaded picture is served, with its hash as the cache key. null when none is uploaded; picture is the fallback.")),
				"limits": schema([]string{"maxDrops", "maxLiveBytes"}, object{
					"maxDrops":     nullable(object{"type": "integer", "description": "The drops this member may own, as the instance's limits answer for them; null for no limit."}),
					"maxLiveBytes": nullable(object{"type": "integer", "description": "The bytes of this member's live versions, summed, as the instance's limits answer for them; null for no limit."}),
				}),
				"agent": schema([]string{"connected", "clientName", "hasReadComments"}, object{
					"connected":       object{"type": "boolean", "description": "The member has an MCP sign-in that has not expired. MCP over a personal token alone does not count."},
					"clientName":      nullable(str("The newest live sign-in's client, such as Claude Code; null when not connected.")),
					"hasReadComments": object{"type": "boolean", "description": "The member's agent has read comments over MCP at least once."},
				}),
			}),
			"Notification": schema([]string{"id", "kind", "drop", "commentId", "actor", "count", "excerpt", "createdAt", "read", "threadIsMine"}, object{
				"id":           str("ULID."),
				"kind":         object{"type": "string", "description": "One of " + strings.Join(NotificationKinds(), ", ") + "; a client shows a kind it does not know by its drop. access_request is the actor asking the reader, the drop's owner, for access to it; access_added is the actor adding the reader to the drop."},
				"drop":         schema([]string{"slug", "name"}, object{"slug": str(""), "name": nullable(str("The drop's name, null when it has none."))}),
				"commentId":    str("The thread's top-level comment, which is what to open; empty on a query line and on an access line."),
				"actor":        ref("Owner"),
				"count":        object{"type": "integer", "description": "How many events this line stands for: repeats from one person on one drop within ten minutes are one line."},
				"excerpt":      str("The start of the comment that caused it, as one line, at most 140 characters."),
				"createdAt":    timestamp("When the newest event it stands for happened."),
				"read":         object{"type": "boolean"},
				"threadIsMine": object{"type": "boolean", "description": "The reader wrote the thread's top-level comment."},
				"query": described(schema([]string{"source", "name"}, object{"source": str("The connector source; empty if it was deleted since."), "name": str("The query's name.")}),
					"On a query kind, which starts with query_: query_decided (an admin approved or denied one; excerpt says which, with the reason), query_blocked (a grant change stopped one; excerpt is the source), and any other query kind the instance names."),
			}),
			"NotificationPage": schema([]string{"items", "unread", "unreadChangeRequests"}, object{"items": arrayOf(ref("Notification")),
				"nextCursor":           str("Pass as cursor= for the next page. Absent on the last page."),
				"unread":               object{"type": "integer", "description": "The caller's whole unread count, not the page's."},
				"unreadChangeRequests": object{"type": "integer", "description": "How many of the unread lines are change requests (kind change_request)."}}),
			"NotificationsRead": schema(nil, object{
				"ids": object{"type": "array", "items": object{"type": "string"}, "minItems": 1, "maxItems": 200, "description": "The notifications to mark read. Ids that are not the caller's are ignored."},
				"all": object{"type": "boolean", "description": "true marks every unread notification read. Send ids or all, not both."},
			}),
			"Profile": schema([]string{"id", "email", "name", "admin", "avatarUrl", "bio", "dropCount", "createdAt"}, object{
				"id": str("ULID."), "email": str(""), "name": str(""), "picture": str("URL from the identity provider, when it sent one."),
				"admin":     object{"type": "boolean", "description": "Whether the member is an admin of this instance."},
				"avatarUrl": nullable(str("Where the uploaded picture is served, with its hash as the cache key. null when none is uploaded; picture is the fallback.")),
				"bio":       str("The member's own text. Empty when they have not written one."),
				"dropCount": object{"type": "integer", "description": "How many of that member's drops the caller may see, which is what listUserDrops returns."},
				"createdAt": timestamp("When the member first logged in."),
			}),
			"MePatch": schema([]string{"bio"}, object{
				"bio": str("Text, trimmed, at most profiles.maxBioBytes bytes. The cap counts the bytes of the text itself, not of the JSON that carries it, so escaping non-ASCII does not bring a body closer to it."),
			}),
			"Owner":  schema([]string{"id", "email", "name"}, object{"id": str("ULID."), "email": str(""), "name": str("")}),
			"Deploy": deploy,
			"Version": object{"allOf": []object{ref("Deploy"), schema([]string{"createdBy", "purged", "live"}, object{
				"createdBy":   ref("Owner"),
				"purged":      object{"type": "boolean", "description": "The objects are gone; the row stays as history and the version cannot be previewed or published."},
				"live":        object{"type": "boolean"},
				"base":        str("The version this one was built on. Absent for a drop's first version."),
				"root":        str("The published version under this one: itself when it is or was live, otherwise the first such version reached through base. Absent when there is none."),
				"publishable": object{"type": "boolean", "description": "Whether publishVersion would make it live now without force: a version that was live before always is; a draft is when the version it was started from is still live, or holds the live one's files."},
				"previewUrl":  str("This version's own address, v<version>--<slug> under the base domain. The owner, an editor or an admin who opens it is served this version there; the drop's own address always serves the live one. Absent when purged, pending or failed, or when the address would not fit in a DNS label."),
			})}},
			"VersionPage": schema([]string{"items"}, object{"items": arrayOf(ref("Version"))}),
			"VersionFile": schema([]string{"path", "size", "sha256", "contentType"}, object{"path": str("The file's path in the version."),
				"size": object{"type": "integer", "format": "int64"}, "sha256": str("Hex."), "contentType": str("What the drop host serves it as."),
				"reserved": object{"type": "boolean", "description": "True for _dropshelf/queries.yaml, which is stored with the version and never served."}}),
			"Type": schema([]string{"type", "title", "summary", "guide"}, object{"type": str("The type's name, as createDrop takes it."), "title": str(""),
				"summary": str("One line on what it is."), "guide": str("The path of its guide.")}),
			"TypePage":        schema([]string{"items"}, object{"items": arrayOf(ref("Type"))}),
			"VersionFilePage": schema([]string{"items"}, object{"items": arrayOf(ref("VersionFile"))}),
			"Social": schema([]string{"likes", "comments", "likedByMe", "bookmarkedByMe", "openChangeRequests"}, object{
				"likes":              object{"type": "integer", "description": "Everyone's likes on this drop."},
				"comments":           object{"type": "integer", "description": "Everyone's comments on this drop."},
				"likedByMe":          object{"type": "boolean"},
				"bookmarkedByMe":     object{"type": "boolean", "description": "The caller's own bookmark. Nobody else's answer reports it."},
				"openChangeRequests": object{"type": "integer", "description": "Open change requests on this drop: comments marked as change requests that nobody has resolved. Other comments never count."},
			}),
			"Comment": schema([]string{"id", "author", "body", "createdAt", "parentId", "replies", "version", "resolved", "via", "anchor", "number", "changeRequest", "mentions", "reactions", "editedAt"}, object{
				"id": str("ULID."), "author": ref("Owner"), "body": str("Plain text."), "createdAt": timestamp(""),
				"parentId":      nullable(str("The top-level comment this one answers; null on a top-level comment.")),
				"replies":       object{"type": "array", "items": ref("Comment"), "description": "A top-level comment's answers, oldest first. Always empty on a reply: replies are one level deep."},
				"version":       nullable(object{"type": "integer", "description": "The drop's live version when the comment was written; null when nothing was live."}),
				"resolved":      object{"oneOf": []object{ref("CommentResolved"), {"type": "null"}}, "description": "Who resolved a top-level comment and when; null while it is open, and always null on a reply."},
				"via":           nullable(str("The agent client the comment was written through, such as Claude Code, or MCP when the client is not known. Null for a comment written any other way.")),
				"anchor":        object{"oneOf": []object{ref("Anchor"), {"type": "null"}}, "description": "Where the comment is pinned on the page. Null on comments without a pin and on replies."},
				"number":        nullable(object{"type": "integer", "description": "The comment's number on this drop: the nth top-level comment is n, never reused. Null on a reply. A pin shows this number, and the comment routes and parentId accept it in place of the id."}),
				"changeRequest": object{"type": "boolean", "description": "A change request asks for a fix; anything else is conversation. Only a change request is resolved, and only open change requests count as unresolved. Set when the comment is written, and its author may switch it by editing; always false on a reply."},
				"mentions":      described(arrayOf(ref("Owner")), "The people the comment tags, in the order written; each was able to open the drop when it was written. The body holds their names as plain text, written @Name."),
				"reactions":     described(arrayOf(ref("Reaction")), "The emoji people gave the comment, always in the order thumbsup, heart, laugh, tada, surprised, eyes, pray, rocket. Empty when there are none."),
				"editedAt":      nullable(timestamp("When the author last edited the comment; null when they never have.")),
			}),
			"Reaction": schema([]string{"emoji", "count", "mine", "by"}, object{
				"emoji": object{"type": "string", "enum": reactionNames, "description": "The reaction, by name."},
				"count": object{"type": "integer", "minimum": 1, "description": "Everyone who gave it."},
				"mine":  object{"type": "boolean", "description": "Whether the caller gave it."},
				"by":    described(arrayOf(ref("Owner")), "The first ten who gave it, oldest first."),
			}),
			"Anchor":     anchorSchema(true),
			"AnchorSpot": anchorSchema(false),
			"CommentResolved": schema([]string{"by", "at", "version"}, object{
				"by": ref("Owner"), "at": timestamp("When it was resolved."),
				"version": nullable(object{"type": "integer", "description": "The drop's live version when it was resolved; null when nothing was live."}),
			}),
			"CommentPage": schema([]string{"items"}, object{"items": arrayOf(ref("Comment")),
				"nextCursor": str("Pass as cursor= for the next page. Absent on the last page.")}),
			"MentionablePage": schema([]string{"items"}, object{"items": arrayOf(ref("Owner"))}),
			"CommentCreate": schema([]string{"body"}, object{
				"body":          str("Text, trimmed, at most social.maxCommentBytes bytes. The cap counts the bytes of the text itself, not of the JSON that carries it, so escaping non-ASCII does not bring a body closer to it."),
				"parentId":      str("Optional. The top-level comment this one answers, by id or by its number on the drop. A reply to a reply, or to a comment on another drop, is refused."),
				"anchor":        object{"allOf": []object{ref("Anchor")}, "description": "Optional. Pins a top-level comment to one to eight spots on the same page. All spots share the number the server assigns to the comment."},
				"changeRequest": object{"type": "boolean", "description": "Optional. true makes the comment a change request: something to fix, which can be resolved. Refused on a reply."},
				"mentions":      described(object{"type": "array", "maxItems": 10, "items": object{"type": "string"}}, "Optional. The ids of the people the comment tags, from GET /api/v1/drops/{slug}/mentionable, at most 10. Each is told they were mentioned. Repeats and anyone who cannot open the drop are left out without an error."),
			}),
			"CommentPatch": schema(nil, object{
				"body":          str("Optional. The new text, trimmed, at most social.maxCommentBytes bytes, as when writing a comment."),
				"changeRequest": object{"type": "boolean", "description": "Optional. true makes a top-level comment a change request, false makes it a plain comment and clears its resolution. true is refused on a reply."},
				"mentions":      described(object{"type": "array", "maxItems": 10, "items": object{"type": "string"}}, "Optional. The ids of everyone the comment tags after the edit, at most 10; it replaces the list. Only the people not tagged before are told they were mentioned. Repeats and anyone who cannot open the drop are left out without an error."),
			}),
			"ArchiveConfirmation": schema([]string{"revision"}, object{"revision": str("The drop's archiveRevision.")}),
			"Drop": schema([]string{"slug", "type", "url", "owner", "visibility", "role", "name", "description", "social", "retention", "expiresAt", "currentDeploy", "waitingVersion", "createdAt", "updatedAt"}, object{
				"state":             object{"type": "string", "enum": []string{"online", "unpublished", "archived"}},
				"archiveRevision":   str("Owner and admin confirmation value. Refresh after a conflict."),
				"archiveMaxAgeDays": described(object{"type": "integer"}, "Time limit for new archives in whole days. Absent for unlimited."),
				"archivedAt":        timestamp("When the drop went offline."),
				"archiveExpiresAt":  timestamp("Deletion deadline. Omitted when unlimited."),
				"archivedBytes":     object{"type": "integer", "format": "int64"},
				"archivedDeploy":    ref("Deploy"),
				"slug":              str("The subdomain label."),
				"name":              nullable(str("The drop's name, from the request or the page's title; null when it has none.")),
				"description":       nullable(str("From the request or the page's meta description; null when it has none.")),
				"type":              str("What kind of drop it is, fixed when it was created."),
				"url":               str("Where the drop is served."),
				"owner":             ref("Owner"),
				"visibility":        described(object{"type": "string", "enum": []string{"public", "restricted", "private"}}, "public: every member. restricted: the owner, admins and the people added. private: the owner and admins alone; the people added keep their rows and no access meanwhile."),
				"role":              object{"type": []string{"string", "null"}, "enum": []any{"owner", "editor", "viewer", nil}, "description": "The caller's role on this drop; null for a member who sees a public drop with no grant. An admin's is what their ownership or grant gives them."},
				"social":            ref("Social"),
				"retention":         str("Always whole days as Nd, or forever. Retention is stored and computed in whole days, so no finer value can appear here."),
				"expiresAt":         nullable(timestamp("null when the retention is forever.")),
				"currentDeploy":     object{"oneOf": []object{ref("Deploy"), {"type": "null"}}, "description": "null when unpublished or archived."},
				"waitingVersion": object{"oneOf": []object{ref("WaitingVersion"), {"type": "null"}},
					"description": "The version waiting to be made live: the newest ready version newer than the live one, or the newest ready version when nothing is live, never one purged or being purged. null when none waits."},
				"createdAt": timestamp(""),
				"updatedAt": timestamp(""),
			}),
			"WaitingVersion": schema([]string{"id", "version"}, object{
				"id":      str("The deploy's id, which publishes it."),
				"version": described(object{"type": "integer"}, "Its number within the drop, as in \"v5 waiting\"."),
			}),
			"DropPage": schema([]string{"items"}, object{"stateCounts": object{"type": "object", "additionalProperties": object{"type": "integer"}}, "items": arrayOf(ref("Drop")), "nextCursor": str("Pass as cursor= for the next page. Absent on the last page."),
				"total": described(object{"type": "integer"}, "How many drops the listing matches across all its pages. GET /api/v1/drops answers it on the first page, the one without a cursor; later pages and the other drop listings leave it out.")}),
			"SlugAvailability": schema([]string{"available"}, object{
				"available":   object{"type": "boolean"},
				"reason":      object{"type": "string", "enum": []string{"taken", "reserved", "invalid"}, "description": "Present when available is false."},
				"suggestions": arrayOf(str("Free alternatives, the name with a number on the end. Present when reason is taken; may be empty.")),
			}),
			"Plan": described(schema([]string{"changes"}, object{
				"type": str("A new drop only: its type."), "slug": str("A new drop only: its address, generated when omitted."),
				"name": str("A new drop only: its name; blank for none."), "visibility": str("A new drop only."), "retention": str("A new drop only."),
				"base":    str("The version this write was built on. Required once the drop has been live."),
				"note":    str("One line on what the version changes, at most 200 characters."),
				"publish": object{"type": "boolean", "description": "Go live when committed, if nothing was published since base. Defaults to true for a new drop, false otherwise."},
				"changes": object{"type": "object", "description": "Every changed path. null removes it; any other path stays as base has it.",
					"additionalProperties": object{"nullable": true, "allOf": []object{ref("PlanFile")}}},
			}), "The files that differ from base."),
			"PlanFile": schema(nil, object{
				"content":  str("The file inline, at most 5 MB in all per plan after decoding."),
				"encoding": object{"type": "string", "enum": []string{"utf8", "base64"}, "description": "How content is encoded; utf8 when omitted."},
				"sha256":   str("Without content: the file's sha256 as 64 lowercase hex characters, its bytes sent after the plan or copied from a kept version."),
				"size":     object{"type": "integer", "format": "int64", "description": "Without content: the file's size in bytes."},
			}),
			"PlanAccepted": schema([]string{"deploy", "slug", "need", "expiresAt"}, object{"deploy": str("The planned deploy."), "slug": str("The drop."),
				"need":      object{"type": "array", "items": object{"type": "string"}, "description": "Paths to send with sendPlanFile or sendPlanFiles before commitPlan."},
				"expiresAt": object{"type": "string", "format": "date-time", "description": "When an uncommitted plan is closed: ten minutes after it was made."}}),
			"PlanUnchanged": schema([]string{"unchanged"}, object{"unchanged": object{"type": "boolean"}}),
			"DeployAccepted": schema([]string{"deploy", "drop", "queries"}, object{"deploy": ref("Deploy"), "drop": ref("Drop"),
				"queries": object{"type": "array", "items": ref("QueryState"), "description": "The version's queries from _dropshelf/queries.yaml and their approvals; empty without the file."}}),
			"ConnectorSource": schema([]string{"id", "name", "kind", "driver", "config", "secret", "grants", "grantsVersion", "cacheDefault", "cacheMin", "timeout", "maxRows", "maxBytes", "maxConcurrent", "createdAt", "updatedAt"}, object{
				"id": str("The source id."), "name": str("The name queries files use."), "kind": str("sql for a database, mcp for an MCP server, documents for the built-in source."), "driver": str("postgres, snowflake, mcp or documents."),
				"builtIn":       object{"type": "boolean", "description": "Present and true for the source that is built in: it reads each drop's own documents, and it is not changed, tested or deleted."},
				"connections":   object{"type": "integer", "description": "For an MCP server: how many members are connected. On the list and on one source read."},
				"config":        described(object{"type": "object"}, "The driver's fields, never the credential."),
				"secret":        str("set, or env:NAME when the credential is read from the server's environment. Empty for an MCP server with no client secret."),
				"grants":        arrayOf(ref("SourceGrant")),
				"grantsVersion": object{"type": "integer", "format": "int64", "description": "Send it back with grants, so a save over another admin's is refused."},
				"cacheDefault":  str("A duration such as 15m."), "cacheMin": str("A duration such as 1m."), "timeout": str("A duration such as 30s."),
				"maxRows": object{"type": "integer"}, "maxBytes": object{"type": "integer", "format": "int64"}, "maxConcurrent": object{"type": "integer"},
				"createdAt": timestamp("When it was connected."), "updatedAt": timestamp("When it last changed."),
				"usage": described(ref("SourceUsage"), "On the list and on one source read; not on a write's answer."),
			}),
			"SourceUsage": schema([]string{"grants", "drops", "waiting", "errorsDay", "grantQueries"}, object{
				"grants": object{"type": "integer"}, "drops": described(object{"type": "integer"}, "Drops with a kept version that reads the source."),
				"waiting":   described(object{"type": "integer"}, "Queries waiting for an admin."),
				"blocked":   described(object{"type": "integer"}, "Queries that are blocked, of drops out of the trash."),
				"errorsDay": object{"type": "integer", "format": "int64", "description": "Errors of its runs today (UTC)."},
				"grantQueries": described(arrayOf(schema([]string{"kind", "queries"}, object{
					"id":   str("The grant's id; absent on the role's line."),
					"kind": object{"type": "string", "description": "One of " + strings.Join(append(connector.GrantKindNames(), store.GrantRole), ", ") + "."}, "value": str(""), "queries": object{"type": "integer"},
				})), "Every grant in the source's order with the served queries run under it, then the role when an admin's queries run under it."),
			}),
			"ConnectorSourceInput": schema(nil, object{
				"name": str("Lower-case letters, digits, _ and -."), "driver": str("postgres or snowflake."), "config": object{"type": "object"},
				"secret": str("The credential, or ${DROPSHELF_CONNECTOR_NAME}."), "grants": arrayOf(ref("SourceGrant")),
				"grantsVersion": object{"type": "integer", "format": "int64", "description": "The grantsVersion the grants were read at."},
				"cacheDefault":  str("A duration."), "cacheMin": str("A duration."), "timeout": str("A duration."),
				"maxRows": object{"type": "integer"}, "maxBytes": object{"type": "integer", "format": "int64"}, "maxConcurrent": object{"type": "integer"},
			}),
			"ScopeEntry": schema([]string{"schema"}, object{"database": str("Snowflake only."), "schema": str("A schema; alone, everything in it."), "table": str("One table or view in the schema.")}),
			"SourceGrant": schema([]string{"kind", "value", "all"}, object{
				"id":    str("The grant's own id. Send it back to edit the grant, who it is for included: its queries stay bound to it. A grant sent without an id keeps the id of the source's grant for the same grantee, or is new."),
				"kind":  object{"type": "string", "description": "One of " + strings.Join(connector.GrantKindNames(), ", ") + "."},
				"value": str("Who the grant names, such as an email, or empty for a kind that names nobody, such as everyone."),
				"all":   object{"type": "boolean", "description": "Everything the source's role can read, tables granted later included."},
				"scope": arrayOf(ref("ScopeEntry")),
				"policy": object{"type": "string",
					"description": "What a query run under this grant does: " + connector.PolicyWords() + ". Open when left out."},
				"visibility": object{"type": "string", "enum": []string{"any", "restricted"},
					"description": "restricted: only restricted or private drops may run queries under it. Any when left out."},
				"note": str("The admin's own words on why the grant is there, at most 500 characters. Never shown to members."),
			}),
			"GrantRef": schema([]string{"kind"}, object{
				"id":    str("The grant's id; absent for role. A query is bound to the grant itself, and kind and value say who it is for now, or who it was for when bound if the grant has since been removed."),
				"kind":  object{"type": "string", "description": "One of " + strings.Join(append(connector.GrantKindNames(), store.GrantRole), ", ") + "; role is an admin's deploy with no covering grant, the source's whole role."},
				"value": str("Who the grant names, such as an email; absent for a kind that names nobody, such as everyone, and for role."),
			}),
			"Scope": schema([]string{"all"}, object{"all": object{"type": "boolean"}, "scope": arrayOf(ref("ScopeEntry"))}),
			"Impact": schema([]string{"blocked", "restored", "unchecked", "drops"}, object{
				"blocked": object{"type": "integer"}, "restored": object{"type": "integer"},
				"unchecked": object{"type": "integer", "description": "Blocked because they could not be checked without the source's catalog."},
				"drops":     object{"type": "integer", "description": "How many drops those queries are in."},
				"stale":     timestamp("When the catalog used was read, when it was an old one."),
			}),
			"ConnectorTest": schema([]string{"ok", "error"}, object{
				"ok": object{"type": "boolean"}, "error": str("The database's words when ok is false."),
				"tools":     described(arrayOf(ref("SourceTool")), "For an MCP server: every tool it offers, read with your own connection. The counts below are for a database."),
				"relations": object{"type": "integer", "description": "Tables and views the role can read."}, "covered": object{"type": "integer", "description": "How many of them the grants together admit directly."},
				"roleWider": object{"type": "boolean", "description": "The role can read more than the grants admit, and no grant is everything; the role is the hard limit."},
			}),
			"CatalogRelation": schema([]string{"schema", "name", "view", "columns"}, object{
				"database": str("Snowflake only."), "schema": str("The schema."), "name": str("The table or view."), "view": object{"type": "boolean"},
				"columns":   arrayOf(schema([]string{"name", "type"}, object{"name": str("The column."), "type": str("string, int, number, bool, date, timestamp, json or bytes.")})),
				"dependsOn": arrayOf(str("What a view reads, as schema.name.")),
			}),
			"QueryListing": schema([]string{"name", "description", "note", "denied"}, object{
				"name":        str("The query's name in the live version, which denyListing and allowListing take. It differs from an admins' row's name after a rename."),
				"description": str("What the query answers, in its writer's one line."), "note": str("How to read the answer; empty for none."),
				"denied": described(object{"type": "boolean"}, "Whether an admin stopped it being offered to members' agents."), "deniedReason": str("The admin's reason, when one was given."),
			}),
			"QueryStats": schema([]string{"runs", "cacheHits", "errors", "avgMs", "maxMs", "lastRunAt", "asks", "asksStopped"}, object{
				"asks":        described(object{"type": "integer"}, "Asks of a listed query by members' agents, counted apart from the runs they started."),
				"asksStopped": described(object{"type": "integer"}, "Asks that found no connection to run on."),
				"runs":        object{"type": "integer"}, "cacheHits": object{"type": "integer"}, "errors": object{"type": "integer"},
				"avgMs": object{"type": "integer"}, "maxMs": object{"type": "integer"}, "lastRunAt": nullable(timestamp("")), "lastError": str("The newest failure's words."),
			}),
			"QueryApproval": schema([]string{"drop", "source", "name", "hash", "sql", "state", "reason", "note", "decidedAt", "boundTo", "stats7d"}, object{
				"note":    str("The admins' own words on the query; empty for none."),
				"listing": described(ref("QueryListing"), "Present for a query the drop's live version lists for members' agents."),
				"drop":    schema([]string{"id", "slug"}, object{"id": str(""), "slug": str("")}), "source": schema([]string{"id", "name"}, object{"id": str(""), "name": str("")}),
				"name": str("The query's name when it was first deployed."), "hash": str("What approval is keyed on, with the drop and source."), "sql": str("The newest version's SQL; empty for a query that calls an MCP server or reads the drop's own documents."), "tool": str("For a query that calls an MCP server: the tool it calls."), "docs": described(ref("CollectionRead"), "For a query on a drop's own documents: what it reads."),
				"state": object{"type": "string", "enum": []string{"approved", "pending", "denied", "blocked"}}, "reason": str("An admin's reason, or why it was blocked."),
				"priorState": str("What a blocked query goes back to."), "decidedBy": str("The admin, empty for an automatic decision."), "decidedAt": timestamp(""),
				"deployedBy": str("Who deployed the version that serves it."), "boundTo": arrayOf(ref("GrantRef")), "stats7d": ref("QueryStats"),
			}),
			"SourceMember": schema([]string{"id", "name", "email", "state", "connectedAt"}, object{
				"id": str("The member's id."), "name": str(""), "email": str(""),
				"disabled":    object{"type": "boolean", "description": "The member is disabled."},
				"state":       described(object{"type": "string", "enum": []string{"connected", "needs_reauth"}}, "needs_reauth: the server no longer accepts the sign-in."),
				"lastError":   str("Why the connection needs a sign-in, when it does."),
				"connectedAt": timestamp("When they connected."),
			}),
			"ServerProbe": schema([]string{"steps", "auth", "issuer", "registersClients"}, object{
				"steps": arrayOf(schema([]string{"id", "state", "detail"}, object{
					"id":     described(object{"type": "string", "enum": []string{"connect", "signin", "provider"}}, "The step: reaching the server, finding where members sign in, checking that sign-in server."),
					"state":  described(object{"type": "string", "enum": []string{"ok", "failed", "none", "skipped"}}, "none: looked, and the server describes none. skipped: an earlier step settled it."),
					"detail": str("One sentence on how the step went."),
				})),
				"auth":             described(object{"type": "string", "enum": []string{"oauth", "token", "none", ""}}, "How members would sign in: none is a server that asks nobody to. Empty when the check cannot say."),
				"issuer":           str("The sign-in server found, for a source with a client id of its own."),
				"registersClients": object{"type": "boolean", "description": "The sign-in server registers clients itself, so the source needs no client id."},
				"tools":            described(schema([]string{"offered", "readOnly"}, object{"offered": object{"type": "integer"}, "readOnly": object{"type": "integer"}}), "For a server that asks nobody to sign in: how many tools it offers, and how many say of themselves that they only read."),
			}),
			"SourceTool": schema([]string{"name", "description", "readOnly", "writes"}, object{
				"name": str("The tool's name, as a query's tool names it."), "description": str("What the server says the tool does."),
				"inputSchema": described(object{"type": "object"}, "The JSON Schema of the tool's arguments, when the server gives one."),
				"readOnly":    object{"type": "boolean", "description": "The tool says it only reads."},
				"writes":      object{"type": "boolean", "description": "The tool describes itself and does not say it only reads. A drop may not call it."},
			}),
			"DropAccess": schema([]string{"sources"}, object{
				"sources": arrayOf(schema([]string{"name", "connected"}, object{"name": str("The source's name."),
					"connected": object{"type": "boolean", "description": "Whether you are connected to it."}})),
			}),
			"Connection": schema([]string{"source", "url", "auth", "state"}, object{
				"source": str("The source's name."), "url": str("The MCP server's address."), "auth": str("How you sign in: oauth or token."),
				"state":       str("connected, needs_reauth when the server no longer accepts your sign-in, or empty when you are not connected."),
				"lastError":   str("Why the connection needs a sign-in, when it does."),
				"connectedAt": timestamp("When you connected."),
			}),
			"MemberSource": schema([]string{"name", "kind", "driver", "scope", "grants", "cacheDefault", "cacheMin", "maxRows"}, object{
				"cacheDefault": str("How long an answer is cached when the query names no cache, such as 15m."),
				"cacheMin":     str("The shortest cache a query may ask for; a deploy refuses a shorter one."),
				"maxRows":      object{"type": "integer", "description": "The most rows an answer may have; a query answering more is refused, never cut."},
				"name":         str(""), "kind": str("sql for a database, mcp for an MCP server."), "driver": str(""), "scope": ref("Scope"),
				"tools":     described(arrayOf(str("")), "For an MCP server whose allow is listed: the tools a query may call."),
				"allow":     described(object{"type": "string", "enum": []string{"readonly", "listed", "all"}}, "For an MCP server: readonly lets a query call every tool that says of itself that it only reads; listed lets it call the tools in tools; all lets it call every tool, including one that writes."),
				"auth":      described(object{"type": "string", "enum": []string{"oauth", "token", "none"}}, "For an MCP server: how members sign in. none is a server that asks nobody to sign in, with nothing to connect to."),
				"connected": object{"type": "boolean", "description": "For an MCP server: whether you are connected to it, or true when it asks nobody to sign in. A query that calls its tools runs with your own connection."},
				"grants":    described(arrayOf(ref("SourceGrant")), "The grants that name you, with the rules a query of yours runs under; empty for an admin no grant names."),
			}),
			"QueryAnswer": schema([]string{"fetchedAt"}, object{
				"result":    described(object{}, "For a tool call: what the tool returned. A statement answers columns and rows."),
				"columns":   arrayOf(schema([]string{"name", "type"}, object{"name": str(""), "type": str("")})),
				"rows":      arrayOf(object{"type": "array", "items": object{}}),
				"fetchedAt": timestamp("When it was read."),
			}),
			"AskAnswer": schema([]string{"result", "description", "note", "drop", "fetchedAt", "complete"}, object{
				"result":      described(object{}, "For a statement, {columns, rows} as the drop's page gets them. For a read of the drop's own documents, the same, with skipped when a sum left documents out: how many had a value that is not a number. For a call on an MCP server, what the tool returned."),
				"description": str("What the query answers, in its writer's one line."), "note": str("How to read the answer, in its writer's words; empty when there is none."),
				"drop": schema([]string{"slug", "url", "version"}, object{"slug": str("The drop's slug."), "url": str("Where the drop is read as a page."),
					"version": described(object{"type": "integer"}, "The live version, whose query answered.")}),
				"fetchedAt": described(object{"type": "string", "format": "date-time"}, "When the source gave this answer; earlier than now when it comes from the cache."),
				"complete":  described(object{"type": "boolean"}, "False when result is a leading part of the answer."),
				"leftOut": described(object{"type": "object", "additionalProperties": object{"type": "integer"}},
					"Present when complete is false: how much was dropped, as rows, items or bytes."),
				"hint": str("Present when complete is false: what an asker can do, which names the parameters the query takes when it takes any.")}),
			"ListedQueryMatches": schema([]string{"matches"}, object{"matches": arrayOf(ref("ListedQuery")),
				"hint":       str("With no matches: what to pass instead."),
				"nextCursor": str("Present when a list of every query the caller can ask has more: pass it as cursor for the next page.")}),
			"ListedQuery": schema([]string{"drop", "query", "source", "kind", "description", "inputs", "availability"}, object{
				"drop":  schema([]string{"slug", "title", "owner"}, object{"slug": str("The drop's slug."), "title": str("Its title; empty when it has none."), "owner": str("Its owner's name.")}),
				"query": str("The query's name within its drop."), "source": str("The source it reads."),
				"kind":        described(object{"type": "string", "enum": []string{"sql", "mcp", "documents"}}, "sql for a statement on a database, mcp for a call on an MCP server, documents for a read of the drop's own documents."),
				"description": str("What the query answers, in its writer's one line."),
				"inputs":      described(arrayOf(ref("ListedQueryInput")), "The parameters an ask may pass. One with a default may be left out."),
				"availability": described(object{"type": "string", "enum": []string{"ready", "connect_required", "reconnect_required"}},
					"Whether the caller could ask it now, as far as their stored connection to the source says; the source itself is not asked. A database and a drop's own documents are always ready."),
				"collection": str("The collection a query of kind documents reads. The caller may read it through the drop too: fetch /_dropshelf/db/{collection} on the drop's address. Absent for the other kinds."),
				"connectUrl": str("Where the caller connects to the source. Present unless availability is ready.")}),
			"ListedQueryInput": schema([]string{"name", "type"}, object{"name": str("The parameter's name."), "type": str("Its type: string, int, number, bool, date, timestamp or enum."),
				"values": described(arrayOf(object{"type": "string"}), "For an enum, the values it takes."), "default": str("The value used when the ask leaves it out.")}),
			"CollectionRead": schema([]string{"collection"}, object{
				"collection": str("The collection of the drop's own documents it reads."),
				"where": described(arrayOf(schema([]string{"field", "op", "value"}, object{"field": str("A top-level field of a document, or one of id, rev, createdAt, updatedAt, createdBy and updatedBy."),
					"op": str("eq, ne, gt, gte, lt, lte or in."), "value": described(object{"type": []string{"string", "number", "boolean", "null", "array"}}, "The value: text, a number, true or false, for in a list of those, or the text {{name}} for a parameter.")})), "The conditions a document meets to be read. All of them hold."),
				"orderBy": str("What the rows are ordered by: a field for a read of fields; the group, count or an aggregate's column for a grouped read."),
				"desc":    described(object{"type": "boolean"}, "True for descending order."),
				"fields":  described(arrayOf(str("")), "The fields each row returns, in order. Absent for a read that counts or aggregates."),
				"groupBy": str("The field whose values the rows are grouped by. Absent for one row over the whole collection."),
				"count":   described(object{"type": "boolean"}, "True when each row has a count column."),
				"aggs": described(arrayOf(schema([]string{"fn", "field"}, object{"fn": str("sum, min, max, avg or count_distinct."),
					"field": str("The numeric field it reads. For count_distinct a field of any type, or createdBy or updatedBy.")})),
					"The aggregates each row has, as columns named fn_field. A document whose field is not a number is left out of sum, min, max and avg. count_distinct is how many different values the field holds: a missing field and null are not counted."),
			}),
			"DropQuery": schema([]string{"name", "source", "state", "reason", "columns", "viewerParams", "cache", "boundTo", "runs7d"}, object{
				"name": str(""), "source": str(""), "state": object{"type": "string", "enum": []string{"approved", "pending", "denied", "blocked"}}, "reason": str(""),
				"columns": arrayOf(schema([]string{"name", "type"}, object{"name": str(""), "type": str("")})), "viewerParams": arrayOf(str("")),
				"cache": str("The query's own cache time, empty for the source's default."), "boundTo": arrayOf(ref("GrantRef")), "runs7d": ref("QueryStats"),
				"tool":    str("For a query that calls an MCP server: the tool it calls."),
				"docs":    described(ref("CollectionRead"), "For a query on the drop's own documents: what it reads."),
				"listing": described(ref("QueryListing"), "Present for a query the live version lists for members' agents."),
			}),
			"QueryState": schema([]string{"name", "source", "state", "boundTo"}, object{
				"name":    str("The query's name in _dropshelf/queries.yaml."),
				"source":  str("The connector source it reads."),
				"boundTo": described(arrayOf(ref("GrantRef")), "What it runs under: the grant it was deployed with."),
				"state":   object{"type": "string", "enum": []string{"approved", "pending", "denied", "blocked"}, "description": "approved runs for viewers; pending waits for an admin and runs only on preview addresses for the drop's managers; denied and blocked never run."},
			}),
			"DropPatch": schema(nil, object{
				"name":        str("At most 120 characters, trimmed; an empty string clears it. The owner, an admin or an editor."),
				"description": str("At most 1000 characters, trimmed, newlines allowed; an empty string clears it. The owner, an admin or an editor."),
				"retention":   str("Whole days as Nd, from 1d to the instance maximum, or forever."),
				"slug":        str("A new name, under the same rules as the slug query parameter of createDrop. The old name is free as soon as the answer comes back."),
				"visibility":  described(object{"type": "string", "enum": []string{"public", "restricted", "private"}}, "Only the owner or an admin may change it. Private is the owner and admins alone."),
			}),
			"Grant": schema([]string{"email", "role", "user", "addedAt"}, object{
				"email":   str("The canonical address the invitation was stored under."),
				"role":    object{"type": "string", "enum": []string{"viewer", "editor"}},
				"user":    object{"oneOf": []object{ref("Owner"), {"type": "null"}}, "description": "null until that address has logged in."},
				"addedAt": timestamp(""),
			}),
			"GrantPage": schema([]string{"items"}, object{"items": arrayOf(ref("Grant"))}),
			"GrantCreate": schema([]string{"email"}, object{"email": str("A bare address such as colleague@example.com."),
				"role": object{"type": "string", "enum": []string{"viewer", "editor"}, "description": "Optional. Left out, an existing person keeps their role and a new one is a viewer."}}),
			"Token": schema([]string{"id", "name", "prefix", "createdAt", "lastUsedAt", "expiresAt"}, object{
				"id": str("ULID."), "name": str("The label given at creation."), "prefix": str("The first 8 characters after odp_, for recognising the token."),
				"createdAt": timestamp("For a sign-in from an MCP client, when the member approved it."), "lastUsedAt": nullable(timestamp("Updated at most once a minute. For a sign-in from an MCP client or the CLI, its latest use across refreshes.")),
				"expiresAt": timestamp("For a sign-in from an MCP client, the current access token's expiry, which the client renews by itself."),
				"oauth": schema([]string{"client", "renewsUntil"}, object{
					"client":      str("The MCP client the member signed in from, as its metadata document names it."),
					"renewsUntil": timestamp("When the sign-in ends whatever the client does: tokens.maxTTL after approval. Revoking the entry ends it now."),
				}),
			}),
			"TokenPage": schema([]string{"items"}, object{"items": arrayOf(ref("Token"))}),
			"LiveMoved": schema([]string{"live", "changed", "yours"}, object{
				"live": schema([]string{"deploy", "version", "by", "at"}, object{
					"deploy": str("The live version's id."), "version": object{"type": "integer"}, "by": str("The member who made it."),
					"at": timestamp("When it finished."), "note": str("Its note, when it has one."),
				}),
				"root":     str("The published version the refused one was started from."),
				"changed":  arrayOf(schema([]string{"path", "change"}, object{"path": str("A file's path."), "change": object{"type": "string", "enum": []string{"added", "modified", "removed"}}})),
				"yours":    arrayOf(str("A path the refused version changed against its root.")),
				"rootGone": object{"type": "boolean", "description": "The root's files are no longer kept, so nothing could be compared; changed and yours are empty."},
			}),
			"UploadTicketCreate": schema([]string{"slug"}, object{
				"slug":       str("The drop to create, or an existing site of yours to upload a new version of."),
				"retention":  str("For a new drop: whole days as Nd, or forever. Defaults to the instance default."),
				"visibility": described(object{"type": "string", "enum": []string{"public", "restricted", "private"}}, "For a new drop: public (default), restricted, or private."),
				"type":       str("For a new drop: its type; site when omitted."),
				"base":       str("For an existing drop with a live version: required, the version the upload is built on."),
				"note":       object{"type": "string", "maxLength": 200, "description": "One line on what the upload changes; the version carries it."},
			}),
			"UploadTicket": schema([]string{"ticket", "header", "uploadUrl", "slug", "newDrop", "expiresAt"}, object{
				"ticket":     str("The secret, odu_ followed by 43 characters. Send it in the header named by header; it is shown once."),
				"header":     str("Always X-Dropshelf-Upload."),
				"uploadUrl":  str("Where to POST the zip."),
				"slug":       str("The drop the ticket uploads to."),
				"newDrop":    object{"type": "boolean", "description": "Whether the upload will create the drop."},
				"expiresAt":  timestamp("Ten minutes after it was issued."),
				"notApplied": arrayOf(str("")),
			}),
			"BrowserLinkCreate": schema(nil, object{
				"version": object{"type": "integer", "minimum": 1, "description": "A version to open the preview of. Without it the link opens the drop's own address."},
				"path":    str("The page to land on, a path on the drop's own address such as /about. Defaults to /."),
			}),
			"BrowserLink": schema([]string{"url", "expiresAt", "expiresInSeconds", "sessionSeconds"}, object{
				"url":              str("The link. Open it once, in a browser of your own; it is shown once."),
				"expiresAt":        timestamp("When the link stops working if nobody has opened it."),
				"expiresInSeconds": object{"type": "integer", "description": "How long the link stays good if nobody opens it, counted from this answer, for telling a person without reading a clock."},
				"sessionSeconds":   object{"type": "integer", "description": "How long the browser stays signed in to the drop once the link is opened."},
			}),
			"TokenCreate": schema([]string{"name"}, object{
				"name":      str("1 to 64 characters."),
				"expiresIn": str("A duration such as 90d or 12h. Defaults to tokens.defaultTTL, capped at tokens.maxTTL."),
			}),
			"NewToken": object{"allOf": []object{ref("Token"), schema([]string{"token"}, object{"token": str("The plaintext. Shown once; store it now.")})}},
			"UserPatch": schema([]string{"disabled"}, object{
				"disabled": object{"type": "boolean"},
			}),
			"OwnerStats": schema([]string{"drops", "liveBytes"}, object{
				"archivedDrops": object{"type": "integer"}, "archivedBytes": object{"type": "integer", "format": "int64"},
				"drops":     object{"type": "integer", "description": "Drops owned, including archived drops."},
				"liveBytes": object{"type": "integer", "format": "int64", "description": "The bytes of those drops' live deploys. Kept versions and drafts do not count."},
			}),
			"AdminUser": schema([]string{"id", "email", "name", "admin", "disabledAt", "createdAt", "lastLoginAt", "stats"}, object{
				"id": str("ULID."), "email": str(""), "name": str(""), "admin": object{"type": "boolean"},
				"disabledAt": nullable(timestamp("null when the user is active.")), "createdAt": timestamp(""), "lastLoginAt": timestamp(""),
				"stats": ref("OwnerStats"),
			}),
			"AdminUserPage":   schema([]string{"items"}, object{"items": arrayOf(ref("AdminUser"))}),
			"TransferAllBody": schema([]string{"to"}, object{"to": str("The recipient's user id.")}),
			"CollectionStat": schema([]string{"name", "docs", "bytes", "shared"}, object{"name": str("The collection."), "docs": object{"type": "integer"}, "bytes": object{"type": "integer", "format": "int64", "description": "The stored form's bytes."},
				"shared": object{"type": "boolean", "description": "Whether anyone who can open the drop may change and delete the collection's documents on the drop host, not only each document's creator. Set with shareCollection. A shared collection is listed even when it holds no document."}}),
			"DocConflict": schema([]string{"id", "read", "stored"}, object{"id": str("The document."),
				"read":   object{"type": "integer", "format": "int64", "description": "The rev the caller read."},
				"stored": object{"type": "integer", "format": "int64", "description": "The rev it has now."}}),
			"ImportReport": schema([]string{"dryRun", "applied", "created", "recreated", "replaced", "unchanged", "authoredByYou", "conflicts", "conflictsTotal", "errors", "errorsTotal", "after", "limits"}, object{
				"dryRun": object{"type": "boolean"}, "applied": object{"type": "boolean", "description": "Whether this import committed."},
				"created": object{"type": "integer"}, "recreated": object{"type": "integer", "description": "Documents a line carried a rev for that no longer existed."},
				"replaced": object{"type": "integer"}, "unchanged": object{"type": "integer"},
				"authoredByYou": object{"type": "integer", "description": "New documents whose line named another author and which the importer, an editor, now authors."},
				"conflicts":     described(arrayOf(ref("DocConflict")), "At most 100; conflictsTotal counts all."), "conflictsTotal": object{"type": "integer"},
				"errors":      described(arrayOf(schema([]string{"line", "reason"}, object{"line": object{"type": "integer"}, "reason": str("Why the line was refused.")})), "At most 100, in line order; errorsTotal counts all."),
				"errorsTotal": object{"type": "integer"},
				"quota":       str("Which drop limit the file is over: docs, bytes or collections. Set on a 507, and on a 422 or 409 whose file is also over a limit."),
				"after":       schema([]string{"docs", "bytes", "collections"}, object{"docs": object{"type": "integer"}, "bytes": object{"type": "integer", "format": "int64"}, "collections": object{"type": "integer"}}),
				"limits":      schema([]string{"docs", "bytes", "collections"}, object{"docs": object{"type": "integer"}, "bytes": object{"type": "integer", "format": "int64"}, "collections": object{"type": "integer"}}),
			}),
			"DocumentPage": schema([]string{"items"}, object{"items": arrayOf(object{"type": "object", "description": "A document: its own keys beside id, rev, createdBy, updatedBy, createdAt and updatedAt."}),
				"nextCursor": str("Pass as cursor= for the next page. Absent on the last page.")}),
			"DeleteDocuments": schema(nil, object{"ids": object{"type": "array", "items": object{"type": "string"}, "maxItems": 1000},
				"documents": object{"type": "array", "maxItems": 1000, "items": schema([]string{"id"}, object{"id": object{"type": "string"},
					"rev": object{"type": "integer", "format": "int64", "description": "The rev it was read with. Absent or 0 deletes whatever is stored."}})}}),
			"DeleteReport": schema([]string{"deleted", "missing", "conflicts"}, object{"deleted": object{"type": "integer"},
				"missing": arrayOf(object{"type": "string"}), "conflicts": arrayOf(ref("DocConflict"))}),
			"PlatformDBLimits": schema([]string{"maxCollectionsPerDrop", "maxDocsPerDrop", "maxDocsPerMemberPerDrop", "maxDocBytes", "maxBytesPerDrop", "maxImportBytes", "writesPerMinutePerMember", "maxSubscribersPerDrop", "maxSubscribersPerMember"}, object{
				"maxCollectionsPerDrop": object{"type": "integer"}, "maxDocsPerDrop": object{"type": "integer"},
				"maxDocsPerMemberPerDrop":  object{"type": "integer", "description": "A member's share of a drop's documents, by createdBy."},
				"maxDocBytes":              object{"type": "integer", "format": "int64", "description": "The request body of one write."},
				"maxBytesPerDrop":          object{"type": "integer", "format": "int64"},
				"maxImportBytes":           object{"type": "integer", "format": "int64", "description": "The largest body importCollection accepts."},
				"writesPerMinutePerMember": object{"type": "integer", "description": "Per drop, per replica."},
				"maxSubscribersPerDrop":    object{"type": "integer", "description": "Open streams per drop, per replica."},
				"maxSubscribersPerMember":  object{"type": "integer", "description": "Open streams per member per drop, per replica."},
			}),
			"PlatformAssetsLimits": schema([]string{"maxFileBytes", "maxBytesPerDrop", "writesPerMinutePerMember"}, object{
				"maxFileBytes":             object{"type": "integer", "format": "int64", "description": "The largest asset one upload may be."},
				"maxBytesPerDrop":          object{"type": "integer", "format": "int64", "description": "All assets on a drop together."},
				"writesPerMinutePerMember": object{"type": "integer", "description": "Per drop, per replica."},
			}),
			"DropDB": schema([]string{"docs", "bytes", "limits", "collections"}, object{
				"docs": object{"type": "integer"}, "bytes": object{"type": "integer", "format": "int64"},
				"limits":      described(ref("PlatformDBLimits"), "The instance's platform.db limits, as getInstance reports them, with maxBytesPerDrop replaced by the drop's own cap."),
				"collections": arrayOf(ref("CollectionStat")),
			}),
			"DropAsset": schema([]string{"id", "url", "name", "type", "size", "createdBy", "createdAt"}, object{
				"id": str("ULID."), "url": str("The asset's path on the drop's own address, /_dropshelf/assets/<id>."),
				"name": str("The sanitised file name."), "type": str("The type the asset is stored and served with."),
				"size": object{"type": "integer", "format": "int64"}, "createdBy": str("The uploader's user id."), "createdAt": timestamp(""),
			}),
			"DropAssetPage": schema([]string{"items", "next", "usage"}, object{
				"items": arrayOf(ref("DropAsset")), "next": nullable(str("The cursor of the next page; null on the last.")),
				"usage": schema([]string{"usedBytes", "maxBytes", "maxFileBytes"}, object{
					"usedBytes":    object{"type": "integer", "format": "int64", "description": "Stored and reserved bytes."},
					"maxBytes":     object{"type": "integer", "format": "int64", "description": "The drop's cap on all its assets."},
					"maxFileBytes": object{"type": "integer", "format": "int64", "description": "The drop's cap on one asset."},
				}),
			}),
			"SetDropRetentionBody": schema([]string{"retention", "revision"}, object{"retention": str("A lifetime such as 7d or forever."), "revision": str("The archiveRevision shown in the admin list.")}),
			"SetDropOwnerBody":     schema([]string{"email", "revision"}, object{"email": str("The recipient's address."), "revision": str("The archiveRevision shown in the admin list.")}),
			"TransferDropBody":     schema([]string{"email"}, object{"email": str("The recipient's address.")}),
			"TransferResult":       schema([]string{"moved"}, object{"moved": arrayOf(str("A slug moved, in the order moved."))}),
			"Settings": schema([]string{"config", "version", "reaperLastRun"}, object{
				"config":        str("The effective configuration as YAML, secrets redacted."),
				"version":       str("The server build."),
				"reaperLastRun": nullable(timestamp("When the reaper last ran on the replica that answered; null before its first run.")),
			}),
			"Instance": schema([]string{"version", "baseURL", "types", "authProvider", "baseDomain", "retention", "limits", "tokens", "deploy", "social", "visibility", "profiles", "platform", "mcp", "features"}, object{
				"features":     arrayOf(str("A capability this build serves, such as connectors.")),
				"visibility":   schema([]string{"allowPrivate"}, object{"allowPrivate": object{"type": "boolean", "description": "Whether a drop may be made private here (visibility.allowPrivate). Off until the operator turns it on; a private drop is still read as private either way."}}),
				"version":      str("The server build."),
				"baseURL":      object{"type": "string", "format": "uri", "description": "The instance's public address, without a trailing slash."},
				"types":        object{"type": "array", "items": object{"type": "string"}, "description": "The drop types createDrop accepts."},
				"authProvider": object{"type": "string", "enum": []string{"none", "oidc"}},
				"baseDomain":   str("Drops are served at <slug>.<baseDomain>."),
				"retention": schema([]string{"default", "presets", "maxCustom", "allowForever"}, object{
					"archiveMaxAgeDays": described(object{"type": "integer"}, "Maximum age of new archives in whole days. 0 means unlimited."),
					"default":           str("Always whole days as Nd, e.g. 7d."), "presets": arrayOf(str("Whole days as Nd.")),
					"maxCustom": str("Always whole days as Nd, e.g. 365d. The ceiling for a custom retention."), "allowForever": object{"type": "boolean"},
				}),
				"limits": schema([]string{"maxZipBytes", "maxFiles", "maxFileBytes", "maxTotalBytes", "maxDropsPerUser", "maxLiveBytesPerUser"}, object{
					"maxArchivedBytesPerUser": described(object{"type": "integer", "format": "int64"}, "Retained archive bytes per member. 0 means unlimited."),
					"maxZipBytes":             object{"type": "integer", "format": "int64"}, "maxFiles": object{"type": "integer"},
					"maxFileBytes": object{"type": "integer", "format": "int64"}, "maxTotalBytes": object{"type": "integer", "format": "int64"},
					"maxDropsPerUser":     object{"type": "integer", "description": "0 means unlimited."},
					"maxLiveBytesPerUser": object{"type": "integer", "format": "int64", "description": "The bytes of a member's live deploys across their drops. 0 means unlimited."},
				}),
				// Unlike retention, a token lifetime is not held to whole days: internal/config asks only
				// that both are positive and that the default is not above the ceiling. So a value that is
				// a whole number of days renders as Nd and anything finer renders in Go's duration format,
				// and a client that parses only Nd reads the wrong shape from an instance configured in
				// hours.
				"tokens": schema([]string{"defaultTTL", "maxTTL"}, object{
					"defaultTTL": str("A token lifetime: whole days as Nd (e.g. 90d), or a Go duration when it is not a whole number of days (e.g. 12h0m0s)."),
					"maxTTL":     str("A token lifetime: whole days as Nd (e.g. 365d), or a Go duration when it is not a whole number of days (e.g. 732h0m0s). A longer expiresIn is capped to this, not refused."),
				}),
				"deploy": schema([]string{"keepHistory", "keepDrafts"}, object{
					"keepHistory": object{"type": "integer", "description": "How many versions that were live before each drop keeps besides the live one, newest to stop being live first. 0 keeps none."},
					"keepDrafts":  object{"type": "integer", "description": "How many drafts, versions that were never live, each drop keeps, counted apart. A draft its own author built on again goes. 0 keeps none."},
				}),
				"social": schema([]string{"maxCommentBytes"}, object{
					"maxCommentBytes": object{"type": "integer", "description": "The longest comment addComment accepts, in bytes after trimming."},
				}),
				"profiles": schema([]string{"maxAvatarBytes", "maxBioBytes"}, object{
					"maxAvatarBytes": object{"type": "integer", "format": "int64", "description": "The largest avatar putAvatar accepts, in bytes."},
					"maxBioBytes":    object{"type": "integer", "description": "The longest bio updateMe accepts, in bytes after trimming."},
				}),
				"platform": schema([]string{"db", "assets", "connectors"}, object{
					"db": schema([]string{"enabled"}, object{
						"enabled": object{"type": "boolean", "description": "Whether this instance serves the drop database at /_dropshelf/db on every drop host. Off means the routes answer 404; read this before offering a drop any data."},
						"limits":  described(ref("PlatformDBLimits"), "Present when enabled is true."),
					}),
					"assets": schema([]string{"enabled"}, object{
						"enabled": object{"type": "boolean", "description": "Whether this instance serves uploaded assets at /_dropshelf/assets on every drop host. Off means the routes answer 404."},
						"limits":  described(ref("PlatformAssetsLimits"), "Present when enabled is true: the instance's limits on uploaded assets."),
					}),
					"connectors": schema([]string{"enabled"}, object{
						"listedQueries": object{"type": "boolean", "description": "Whether a query that a drop lists can be found and asked by members' agents. Left out when they cannot, which is always so with connectors off."},
						"enabled":       object{"type": "boolean", "description": "Whether a drop may read company data through connector sources: a deploy may carry _dropshelf/queries.yaml and drop hosts serve /_dropshelf/connect. Off means the queries file is refused and the routes answer 404."},
					}),
				}),
				"mcp": schema([]string{"url", "oauth"}, object{
					"url":   str("The MCP endpoint, Streamable HTTP."),
					"oauth": object{"type": "boolean", "description": "Whether an MCP client can sign in with OAuth. When false, it needs a personal access token as a bearer credential."},
				}),
			}),
		},
	}
}

// OpenAPI builds the 3.1 document for an instance served at serverURL (no trailing slash).
func OpenAPI(serverURL string) (map[string]any, error) {
	ops := operations()
	registeredOperations(ops)
	return buildOpenAPI(serverURL, (&handlers{}).routes(), ops)
}

// buildOpenAPI assembles the document from a route table and an operations map, and refuses to
// describe a surface where the two disagree. It consumes ops.
func buildOpenAPI(serverURL string, routes []route, ops map[string]operation) (map[string]any, error) {
	paths := object{}
	for _, rt := range routes {
		op, ok := ops[rt.operationID]
		if !ok {
			return nil, fmt.Errorf("openapi: route %s %s has no operation %q", rt.method, rt.path, rt.operationID)
		}
		item, _ := paths[docPath(rt.path)].(object)
		if item == nil {
			item = object{}
			paths[docPath(rt.path)] = item
		}
		o := object{"operationId": rt.operationID, "summary": op.summary, "responses": op.responses}
		if op.description != "" {
			o["description"] = op.description
		}
		if len(op.params) > 0 {
			o["parameters"] = op.params
		}
		if op.requestBody != nil {
			o["requestBody"] = op.requestBody
		}
		// An empty, non-nil list is a public operation: no credential at all.
		if op.security != nil {
			o["security"] = op.security
		}
		item[strings.ToLower(rt.method)] = o
		delete(ops, rt.operationID)
	}
	if len(ops) > 0 {
		names := make([]string, 0, len(ops))
		for k := range ops {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("openapi: operations without a route: %s", strings.Join(names, ", "))
	}
	return object{
		"openapi": "3.1.0",
		"info": object{
			"title":   "dropshelf API",
			"version": apiVersion,
			"description": "Deploy a static site with one request, poll until it is live, redeploy, change retention, delete. " +
				"Authenticate with a bearer token (Authorization: Bearer odp_...) or the dashboard session cookie. " +
				"Errors are RFC 9457 application/problem+json. The agent guide is at /docs/agents.md and the platform guide at /docs/platform.md.",
			// The repository ships the Apache-2.0 text, so this is the licence of the described server as
			// well as of the document. identifier is the 3.1 SPDX form and excludes url.
			"license": object{"name": "Apache-2.0", "identifier": "Apache-2.0"},
		},
		"servers":    []object{{"url": serverURL}},
		"security":   []object{{"bearer": []string{}}, {"session": []string{}}},
		"paths":      paths,
		"components": components(sessionCookieName(serverURL)),
	}, nil
}

// OpenAPIJSON is the served form: indented, with a trailing newline.
func OpenAPIJSON(serverURL string) ([]byte, error) {
	doc, err := OpenAPI(serverURL)
	if err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// OpenAPIYAML is the checked-in form. yaml.v3 sorts map keys, so the output is stable across runs.
func OpenAPIYAML(serverURL string) ([]byte, error) {
	doc, err := OpenAPI(serverURL)
	if err != nil {
		return nil, err
	}
	return yaml.Marshal(doc)
}

// docPath is a route's path as the document writes it: the ServeMux's {name...} wildcard, which
// spans slashes, is {name} there, matching the parameter of that name.
func docPath(p string) string { return strings.ReplaceAll(p, "...}", "}") }
