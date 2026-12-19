---
name: dropshelf
description: Publish a static site or a build output folder as a drop on the organisation's dropshelf instance with one HTTP call, then poll, redeploy, change retention or delete it. Use when asked to publish, share or host a static site, a report, a prototype or a build output internally, or to build a site that knows who its visitor is or stores and syncs data.
---
# Deploying to dropshelf

dropshelf hosts drops for one organisation. A drop is a static site a member publishes at its own address under the instance's domain. You upload a zip, it answers with a URL, and the drop expires after its retention period unless its retention is forever. Only signed-in members of the organisation can open drops.

## Before you start

- `DROPSHELF_URL` is the dashboard origin, for example `https://drop.example.com`, with no trailing slash. It is the page the token came from.
- `DROPSHELF_TOKEN` is a personal access token. A person creates one in the dashboard under Tokens. It starts with `odp_` and is shown once. Send it as `Authorization: Bearer $DROPSHELF_TOKEN` on every request. Tokens cannot create tokens.

Every error is `application/problem+json` with `status` and `title`, plus a `detail` whenever there is something you can change. Read `detail` first.

## Read the type's guide first

Each kind of drop has a guide. `GET /api/v1/types` lists the types, and a site's guide is at `$DROPSHELF_URL/api/v1/types/site/guide`. Read it before you create or change a drop. Both routes are public.

## With the CLI

With a shell, the `dropshelf` CLI is the shortest path. If it is not installed, `https://drop.example.com/start.md` on your instance says how to install it and sign in. Then work in the site's folder:

```bash
dropshelf push --type site --slug lunch-votes --note "First version"   # creates the drop and goes live
dropshelf push --note "Fixed the header typo from Kari's comment"        # a draft: only what changed is sent
dropshelf publish                                                        # makes this folder's last push live
```

The CLI has its own skill, which `dropshelf skills install` adds, and `dropshelf guide site` prints the rules for publishing. Follow those and skip the rest of this guide.

## Deploy a folder

Without the CLI, upload a zip:

1. Build the site so that `index.html` is at the top of the output folder.
2. Zip the folder's contents, not the folder itself:

```bash
cd dist && zip -qr ../site.zip . && cd ..
```

3. Upload it as a drop of type `site`. `type` is required; `GET /api/v1/instance` lists the instance's types under `types`. `slug` is optional; a name is generated when it is missing. `retention` is `1d` to `365d` or `forever` and defaults to the instance default:

```bash
curl -sS -X POST "$DROPSHELF_URL/api/v1/drops?type=site&slug=lunch-votes&retention=30d" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" \
  -H "Content-Type: application/zip" \
  --data-binary @site.zip
```

The answer is `202` with `deploy.id` and `drop.url`. The upload runs in the background.

4. Wait for the deploy to finish, using the `deploy.id` from the previous answer:

```bash
curl -sS "$DROPSHELF_URL/api/v1/deploys/$DEPLOY_ID?wait=30s" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN"
```

`status` is `pending`, `live`, `ready`, `failed` or `superseded`. Poll again while it is `pending`. When it is `live` the answer carries `drop.url`; open it or hand it to the person you are working for. `ready` is a draft you uploaded with `publish=false`, waiting to be published. When it is `failed`, `error` says why; fix the zip and redeploy. `superseded` means a newer deploy of that drop replaced this one, so ask about the newer deploy instead.

## Redeploy

```bash
curl -sS -X POST "$DROPSHELF_URL/api/v1/drops/lunch-votes/deploys?base=$BASE_ID&note=Fixed%20the%20header" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" \
  -H "Content-Type: application/zip" \
  --data-binary @site.zip
```

Same `202`, same polling. The old version keeps serving until the new one is live. A redeploy needs no `type`. `base` is the id of the version your files are built on, the one you last uploaded or read; it is required once the drop has been live. `note` is one line on what the version changes. To send only the files that changed, post a JSON plan to the same route instead: the site guide says how.

## Drafts, versions and preview

Add `publish=false` to either upload and the deploy finishes as `ready` instead of going live. Nothing changes for visitors. List every version of a drop, newest first:

```bash
curl -sS "$DROPSHELF_URL/api/v1/drops/lunch-votes/deploys" -H "Authorization: Bearer $DROPSHELF_TOKEN"
```

Each entry says whether it is `live`, and carries a `previewUrl` when it can be looked at: `v<version>--<slug>` under the base domain. That address serves the version to the drop's owner, an editor or an admin. A request with your token works there too.

To look at a drop or a version in a browser of your own, ask for a one-time link that signs that browser in to the drop alone, as you, for `sessionSeconds` (an hour by default):

```bash
curl -sS -X POST "$DROPSHELF_URL/api/v1/drops/lunch-votes/browser-links" -H "Authorization: Bearer $DROPSHELF_TOKEN" -H 'Content-Type: application/json' -d '{"version": 3, "path": "/"}'
```

Open the answer's `url` once, in your own browser. Never paste it into a reply, a comment or a file. Both fields are optional; without `version` it opens the live page.

To make a `ready` or `superseded` version the live one:

```bash
curl -sS -X POST "$DROPSHELF_URL/api/v1/drops/lunch-votes/deploys/$DEPLOY_ID/publish" -H "Authorization: Bearer $DROPSHELF_TOKEN"
```

- The answer is the drop, with `currentDeploy` now that version.
- A version that was live before can always be published again: that is a rollback.
- A draft goes live only if nothing was published after the version it was built on. Otherwise the answer is `409` "Live version moved on", naming who published, when, and which files changed. The site guide says what to do.
- A `410` means the version's files have been purged. The instance keeps a fixed number of versions per drop, `deploy.keepHistory` in `GET /api/v1/instance`.

Publishing never changes a drop's data: its documents and assets belong to the drop, not to a version. The site guide's "What a version covers" and "Back up before a risky publish" say what to do first.

## Comments and change requests

People comment on a drop. A comment is either a change request (`"changeRequest": true`, something to fix) or conversation. Every drop answer carries `social.openChangeRequests`, the change requests nobody has resolved.

```bash
curl -sS "$DROPSHELF_URL/api/v1/drops/lunch-votes/comments?openChangeRequests=true" -H "Authorization: Bearer $DROPSHELF_TOKEN"

curl -sS -X POST "$DROPSHELF_URL/api/v1/drops/lunch-votes/comments" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" -H "Content-Type: application/json" \
  -d '{"body":"Fixed in v7: the title is twice as large.","parentId":"4"}'

curl -sS -X PUT "$DROPSHELF_URL/api/v1/drops/lunch-votes/comments/4/resolved" -H "Authorization: Bearer $DROPSHELF_TOKEN"
```

When you change a drop people comment on:

1. Read its open change requests and fix them. Leave conversation alone.
2. Deploy.
3. Reply on each change request the new version fixes, saying what changed, then resolve it.

The rules:

- Every top-level comment has a `number` on its drop, never reused. People write it as #4. The comment routes take it in place of the id, and so does `parentId` in a reply.
- Only a change request can be resolved. `DELETE` on the same path reopens it. Resolving any other comment is a 400.
- The author, the drop's owner, an editor or an admin may resolve, reopen or delete a comment.
- A comment is plain text, at most `social.maxCommentBytes` bytes, which `GET /api/v1/instance` reports.
- Post `"changeRequest": true` yourself only for something that needs fixing.

A comment can cover up to eight spots on one page. The first spot is in `anchor`.
Each spot uses the same fields.

- `path`: the page, without a trailing `index.html`.
- `selector`: a CSS selector built from ids and `nth-of-type` steps.
- `tag` and `text`: the element's tag and the start of its visible text.

Read every spot in `anchor.additional` as well. Each has the same path and a different selector.
Use the text and selector to find each element in your source. Check all the spots before resolving the change request.
One reply or resolution applies to the whole comment.

A new comment may carry an `anchor` of its own. Likes, bookmarks and the rest of the comment routes are in `/openapi.json`.

## Change retention, delete, look around

```bash
curl -sS -X PATCH "$DROPSHELF_URL/api/v1/drops/lunch-votes" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" -H "Content-Type: application/json" \
  -d '{"retention":"forever"}'

curl -sS -X PATCH "$DROPSHELF_URL/api/v1/drops/lunch-votes" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" -H "Content-Type: application/json" \
  -d '{"slug":"lunch-votes-2026","visibility":"restricted"}'

curl -sS -X POST "$DROPSHELF_URL/api/v1/drops/lunch-votes-2026/people" \
  -H "Authorization: Bearer $DROPSHELF_TOKEN" -H "Content-Type: application/json" \
  -d '{"email":"colleague@example.com","role":"editor"}'

curl -sS -X DELETE "$DROPSHELF_URL/api/v1/drops/lunch-votes" -H "Authorization: Bearer $DROPSHELF_TOKEN"

curl -sS "$DROPSHELF_URL/api/v1/drops?q=lunch&type=site" -H "Authorization: Bearer $DROPSHELF_TOKEN"

curl -sS "$DROPSHELF_URL/api/v1/slugs/lunch-votes" -H "Authorization: Bearer $DROPSHELF_TOKEN"
```

`GET /api/v1/drops` takes `q` and `type`. `GET /api/v1/slugs/{slug}` says whether a name is free.

A drop's visibility is `public` unless you say otherwise: pass `visibility` on the upload, or PATCH it later.

| Visibility | Who may open the drop |
| --- | --- |
| `public` | Every member of the organisation |
| `restricted` | Its owner, admins and the people added under `people` |
| `private` | Its owner and admins |

Each person added is a `viewer` or an `editor`. An editor can also redeploy, publish, rename the drop, extend its retention and manage its data. Adding someone already added changes their role when you name one.

## Build a site that uses the platform

A site's page can ask who its visitor is and, when the instance enables them, store and sync JSON documents, accept uploaded assets and read company data, with no backend. It does so through `/_dropshelf/dropshelf.js` on the drop's own host. Before writing such a site, read:

| You work with | Short start | Full reference |
| --- | --- | --- |
| The HTTP API | `$DROPSHELF_URL/docs/platform-patterns.md`, for its page code | `$DROPSHELF_URL/docs/platform.md` |
| The `dropshelf` command | `dropshelf skills show platform-patterns` | `dropshelf guide platform` |
| MCP tools | `get_platform_guide` | `get_platform_guide` with `section` |

The reference carries the instance's switches and limits. As a skill, this file has both beside it: `references/platform-patterns.md`, with its steps in MCP tools, and `references/platform.md`.

## Read company data

Where the instance enables connectors (`platform.connectors.enabled` in `GET /api/v1/instance`), an admin connects sources: databases, and MCP servers such as an issue tracker. A drop's page reads them through named queries. To write one:

1. **Discover.** `GET /api/v1/connectors` lists the sources you may use. `GET /api/v1/connectors/{name}` lists a database's tables and views with their columns, or an MCP server's tools with their arguments. A table you may read only through a view is not listed: read it through the view.
2. **Try.** `POST /api/v1/connectors/{name}/run` with `{"sql": "...", "params": {"from": "2026-10-01"}}` runs one SELECT, checked as a deploy checks it, at most 100 rows, never cached. For an MCP server the body is `{"tool": "name", "args": {...}}`.
3. **Declare.** Put the queries in `_dropshelf/queries.yaml` in the site. The page reads one with `dropshelf.connect('sales').run('daily_signups', {from: '2026-10-01'})`. The platform guide's "Read company data" has the file's format, the parameter types and which grant a query runs under.
4. **Deploy.** The answer's `queries` lists each query with its state and what it runs under (`boundTo`).
   - `approved` runs for visitors from the moment it deploys. `denied` is an admin's refusal.
   - A deploy is refused, and says why, when a query is not covered by your grants, names a table your scope admits only through a view, writes, or names a source you may not use. This holds for every query in the file, so a teammate's query your grants do not cover stops your redeploy too.
   - When an admin narrows or removes the grant a query runs under, it is `blocked` until the grant covers it again or someone it does cover redeploys it.
   - `GET /api/v1/drops/{slug}/queries` shows the live version's queries.

A query can also read the drop's own documents, with no source: it counts or totals a collection for the page, and a member's agent can ask it. The platform guide's "A query on the drop's own documents" has its keys.

## Connect over MCP

If your agent runtime speaks the Model Context Protocol, connect it to the instance's MCP server. Its tools do what the routes above do, with the same rules and the same refusals, and each tool's description says how to use it.

- Endpoint: `$DROPSHELF_URL/mcp`, Streamable HTTP, stateless.
- Authentication: the same personal access token, as `Authorization: Bearer $DROPSHELF_TOKEN`. Where the instance offers it (`mcp.oauth` in `GET /api/v1/instance`), an OAuth sign-in works too: the member adds the endpoint to their client and approves in a browser. `$DROPSHELF_URL/.well-known/oauth-protected-resource` names the authorization server.
- Without a shell, `write_drop_files` sends the files that changed, at most 5 MB inline.
- With a shell, `create_upload` answers a one-time ticket and the `curl` command that uploads the site from disk.
- With a browser of your own, `get_browser_link` answers a one-time link that signs it in to one drop, so you can look at the page and use it.

What the ticket's upload can answer:

| Answer | Meaning | Do this |
| --- | --- | --- |
| `202` with `fileCount` 0 | The deploy is still pending, not an empty upload | Call `publish_version` |
| `401` | The ticket is used or expired | Ask for another |
| A refusal by the deploy rules | A rejected zip, or a deploy already running. The ticket is still usable | Fix the cause and send again |
| `409` "Drop changed" or "Slug taken" | The ticket is spent | Ask for a new one |

A taken name comes back as a tool error whose structured content carries `suggestions`. A drop you may not see is "no such drop".

## Rules the server enforces

- Slugs are 1 to 53 lowercase letters, digits and hyphens, not starting or ending with a hyphen and without `--`. Some names are reserved. `GET /api/v1/slugs/{slug}` says whether one is free before you upload, and when it is taken it lists up to three free alternatives in `suggestions`, each the same name with a number on the end.
- Limits, by default: 100 MB zip, 5000 files, 25 MB per file, 500 MB unpacked. The instance may set others; `413` and `422` answers name the limit that was hit.
- `400` with the title `Invalid type` means a create named no type, or an upload named an unknown type or more than one. `Type cannot change` means a PATCH named `type`, or a redeploy named a type other than the drop's.
- `409` means the slug is taken, a deploy for that drop is already running (wait for it, then retry), or the drop already has the 200 people it can be shared with.
- `503` means this replica has too many deploys in flight, or is shutting down. Wait the `Retry-After` seconds and retry; a draining replica will not free the slot, so another one may answer sooner.
- A `503` on any route can also mean the server could not check your credential. The token is fine: retry in a moment rather than replacing it.
- Only the owner, an editor or an admin may redeploy, publish, rename or change retention, and an editor's retention may not end sooner than the drop's current one. Only the owner or an admin may change visibility or people, or delete a drop. Any member may read a public drop's metadata. A drop you may not see is a 404, the same as an unknown name.
- Opening a drop needs the visitor to be signed in. A token works there too: `curl -H "Authorization: Bearer $DROPSHELF_TOKEN" "$DROP_URL/"`.

The full API is at `$DROPSHELF_URL/openapi.json` and rendered at `$DROPSHELF_URL/docs`.
