# Writing a release's changelog entry

A release has one entry, `docs/changelog/<version>.json`. The [release guide](README.md) explains
how that file becomes both the notes on GitHub and the changelog on the website. This page covers
the file format, the areas, the kinds and the tone.

Follow the [house style](../docs-style/README.md#4-house-style) throughout the entry.

## Who reads it

- **An operator deciding whether to upgrade.** They pick the version they run and read what is
  between it and the newest: first what they must do, then what they get.
- **A member or an agent builder who follows one part of the product.** They filter by area, or
  read one area's own history.
- **A member whose CLI asks them to upgrade.** They want to know whether anything they use changed.
- **Someone arriving from a link or the feed.** They want to see that the project moves, and what
  the last release brought.

An entry reports. The README sells and the docs explain: an entry never repeats a feature tour or
an install step, it links the docs page.

## The file

One file per release, named by the version with no "v":

```json
{
  "version": "0.2.0",
  "summary": "Agents manage drops with fewer MCP calls, and the dashboard includes security fixes.",
  "readFirst": [
    { "area": "agents", "title": "One tool for drop sharing", "body": "Replace `list_people`, `set_visibility`, `add_person` and `remove_person` with `share_drop`." }
  ],
  "items": [
    { "area": "agents", "kind": "new", "breaking": true, "title": "One tool for drop sharing", "body": "Set visibility and roles with `share_drop`.", "href": "/docs/reference/mcp" },

    { "area": "security", "kind": "fixed", "title": "React Router security fixes", "body": "React Router `8.5.4` includes the fixes for `GHSA-mjj8-rxh9-q8f5`, `GHSA-qhgm-jj2j-75wj` and `GHSA-2rq8-3rm6-2w8f`." }
  ]
}
```

- `version`: three numbers. A pre-release (`-rc.N`) gets no file.
- `summary`: one sentence saying what this release is. It is the first line of the notes. A patch
  says what it fixes ("A patch with fixes for the viewer and the MCP server."). A minor names its
  two or three largest changes. The first release says what dropshelf is.
- `readFirst`: only when there is something. See "Read first" below.
- `items`: the changes, each with one `area`, one `kind`, a `title`, a `body` and, where a docs page
  says more, an `href` to it (a site path that starts with `/docs`). An item that came from someone
  outside the maintainers names its pull requests in `prs`, by number. See "Credit" below.
- `breaking` is an optional boolean on an item. Set it to `true` if the change breaks an existing
  integration or workflow. Leave it out otherwise. The item keeps its kind and also appears in
  [Read first](#read-first).

There is no date. A release's date is its tag's, and a file that carries one is refused.

Whether a release is the first, a minor, a patch or a major is read from its number, so the file
does not say it. Keep one item on one line, with a blank line between areas, so a change to one
item is one line in a diff.

Text takes one piece of markup: backticks around a command, a flag, a tool, a key or a value. No
links, bold or lists inside a title or a body.

The format and its checks are in `internal/changelog`. `go test ./internal/changelog/` and
`make release-notes` refuse a file with an unknown field, area or kind, a missing field, a title
that ends with a full stop, a body that does not, an em-dash, or an `href` that is not a docs page.

## The areas

Every change is filed under exactly one area. An area is a part of the product, as a reader thinks
of it. These are the areas, in the order the changelog shows them:

| Key | Short label | Label | What is filed here |
| --- | --- | --- | --- |
| `publishing` | Publishing | Publishing and versions | Putting a drop online and keeping it: uploads, addresses, names, versions, drafts, rollback, retention and expiry, deleting a drop. |
| `access` | Access | Access and sharing | Who gets in: sign-in and the identity provider, sessions, tokens, visibility, the people a drop is shared with, asking for access. |
| `feedback` | Feedback | People and feedback | What people do around a drop: comments, pins, change requests, mentions, reactions, likes, bookmarks, profiles, notifications. |
| `platform` | Platform | Drop platform | What a drop's own page can do: the `dropshelf.js` client, the visitor's identity, the document database, live sync, uploads, limits. |
| `agents` | Agents | Agents, MCP and CLI | How software uses dropshelf: the MCP server and its tools, the CLI and its commands, the REST API, skills and guides, agent sign-in. |
| `connectors` | Connectors | Connectors | Company data in a drop: SQL sources, queries and their checks, MCP servers as sources, connections, the admin's connector settings. |
| `dashboard` | Dashboard | Dashboard and viewer | The web app itself: its shell, lists, search, the viewer and its toolbar, themes, keyboard use. |
| `self-hosting` | Self-hosting | Self-hosting | Running an instance: install, the image and chart, configuration, storage, the database, limits, metrics and logs, backup, the admin panel. |
| `security` | Security | Security | Security fixes, advisories and changes that protect an instance or its data, including fixes in dependencies. |

The short label is what the changelog shows on a chip and next to a group of changes. The label is
the area's full name, used as a heading. The key is what a release file, the changelog's address
(`?area=agents,connectors`) and its feed carry.

### Choosing the area

Most changes can be seen from the dashboard, the CLI and an agent at once, so "where is it" does not
settle the area. Use these rules, in order:

1. **File security fixes under Security**, even when they affect the dashboard, a connector or a
   dependency. Keep routine sign-in and sharing changes under Access.
2. **File a change by what the reader can now do, not by where they click.** A new sharing option is
   Access, although its control is in the dashboard and it has a CLI flag. A pinned comment from the
   terminal is Feedback.
3. **Dashboard is for the web app as a thing**: its shell, lists, viewer, themes and layout. A change
   that only moves, restyles or speeds up a screen goes here.
4. **Agents is for the surface as a thing**: a new or changed command, tool, route, guide or sign-in
   for software. A feature that also gained a tool is filed under the feature's own area, and its
   body names the tool.
5. **Self-hosting is for whoever runs the instance.** A setting, a limit, a metric or an install step
   goes here, even when it switches on a feature of another area. If members also see something
   new, write two items, one for each reader.
6. If two areas still fit, pick the one whose readers would be more surprised to miss it.

One change is one item. Do not repeat an item under a second area to make it easier to find.

### Adding or changing an area

- A key is permanent. It is in every release file, in links people have saved and in the feed, so
  never rename or merge one. A label may be reworded.
- An area is added only when a release has changes for it, never ahead of time. Adding one means a
  new entry in `Areas` in `internal/changelog/changelog.go` and a row in the table above, in the
  same commit. The website keeps the same list with a glyph for each (`AREAS` in its
  `lib/changelog.ts`, and `components/changelog/glyphs.tsx`), and needs the new area before it
  copies a file that uses it.
- Ask the maintainers before adding an area. Do not add one because a release has a change that
  fits badly. Use the last rule above.

## The kinds

| Kind | Use it for |
| --- | --- |
| `new` | Something the reader could not do before: a feature, a command, a tool, a setting, a page. |
| `improved` | Something that existed and now does more, is clearer or is faster, in a way the reader notices. |
| `fixed` | Something that was wrong and is now right. |

- A patch release changes no surface, so it has no `new` item: only `fixed`, and an `improved` item
  for a change the rules still call a patch, such as a clearer message.
- For a breaking change, choose the usual kind and add `"breaking": true`. The label **Breaking**
  appears beside **New**, **Improved** or **Fixed**.
- A security fix has `"area": "security"` and `"kind": "fixed"`. Name the affected component
  and include every advisory identifier. Mark it as breaking only if it breaks existing use.
- In the first release every item is `new`.

## Tone

The docs' house style, and on top of it:

- **Title:** what the reader gets, in about six words, with no full stop. A noun phrase or a short
  statement, never a verb in the past tense: "Ask for access", "Every publish is a version",
  "Clearer first pushes". Not "Added access requests".
- **Body:** one sentence, two at most. Say what it does for the reader, in the present tense. Name
  the thing as the reader meets it: the command, the tool, the key, the screen label.
- **A fix** says what was wrong as the reader saw it. The title is the state now ("A draft previews
  in the viewer"), and the body is what went wrong ("The viewer framed no preview on a drop that had
  never been published.").
- Plain and factual. Say what changed, not how hard it was. No "excited", "huge", "blazing", no
  exclamation marks, no emoji.
- No internal story: no issue numbers, no refactors nobody can see, no "under the hood".
- No roadmap. What is not in the release is not mentioned, except a deprecation with the release
  that removes it.
- Every number and name is checked against the code at the tag, not remembered. Leave a count out
  when the sentence works without it.
- If an item needs a paragraph, it needs a docs page, and the item links it with `href`.

The notes print a title in bold with a full stop after it, then the body: "**Ask for access.** A
member who cannot open a drop asks its owner." Read each item that way before you keep it.

## What goes in, and how much

- Keep the list short. Give a change its own title when a reader would look for it separately.
  Leave out minor styling, wording and maintenance details unless they affect how someone works.
- Combine changes that help someone do the same thing. Choose the area and kind for the main
  change. Mention a smaller improvement in a short second sentence only if it helps the reader.
- For example, one item about pinning a comment to several spots can mention replying at a pin
  and finding the spots in the CLI. Link to the docs for the full instructions.
- Keep distinct changes separate, even within one area. Leave out areas with no significant
  change. A patch still covers every fix a reader could have met.
- Keep security fixes and their advisory identifiers. Keep every required upgrade action in
  Read first, even if the change has no separate item.
- Within an area, order the items by how much they matter to the reader, `new` before `improved`
  before `fixed` when in doubt. The notes list a kind's items in the file's order.

## Credit

The notes thank everyone outside the maintainers who opened or co-authored a pull request in the
release. Nobody writes their names: the entry names the pull request, and the notes look up who
made it.

- Put the pull request's number on the item it became: `"prs": [13]`. That item's line in the notes
  ends with "Thanks to" and each person's GitHub account.
- A pull request no item names still gets its people thanked, in one line after the changes. `make
  release-notes` says whose, so you can name it on the item it belongs to.
- The people are the account that opened the pull request and each `Co-authored-by` in its merged
  commit whose address is GitHub's no-reply one. The maintainers, listed in
  [`maintainers`](maintainers), and accounts GitHub runs are left out.
- The look-up uses `gh`, so `make release-notes` needs it signed in. A Read first note names no
  pull requests.

## Read first

**What would an operator or someone maintaining an integration need to check, change or plan
before upgrading?** Put those actions in **Read first**. If readers can safely discover a change
after upgrading, keep it in the regular items or leave it out.

The changelog combines these notes across releases into one upgrade checklist. It keeps the
whole checklist when a reader filters changes by area.

Each item marked `"breaking": true` appears here automatically. Say what to do in its body.
If the upgrade needs separate instructions, add a `readFirst` note with the **same area and
title**. Its body replaces the item's body in the checklist so the task appears once.
Put other upgrade tasks in `readFirst` too. Write one note per task and keep related steps together.

| Include | Tell the reader |
| --- | --- |
| Every breaking change, including a removal or rename | What breaks, the exact names affected and how to replace or adapt them. |
| A changed default that can disrupt a workflow or silently change its result | What will happen and how to keep the old behaviour. |
| A migration that needs preparation or affects rollout or rollback | What to do and whether the previous version can run against the new schema. Always cover a patch migration. |
| A higher minimum CLI version | Which version is required and how to upgrade. |
| A deprecation that needs preparation | What to switch to and which release removes the old option. |
| A fix that requires action, including a security fix | What to check or change. Keep the fix and any advisory in the regular items too. |

For example, when `write_drop_files` starts creating drafts, an automated publish can leave a
drop offline. Read first should say to pass `publish: true`. A link opening in the viewer instead
of a new tab belongs in the regular Dashboard items.

The [versioning policy](../../docs/versioning.md) says which changes a release may contain.

- `title`: what changed, as a statement: "Kept history is now two settings".
- `body`: what to do, in one or two sentences. Every note says what to do.
- `area`: the area the change belongs to, by the same rules as an item. A note takes neither
  `kind` nor `breaking`.

Leave `readFirst` out when there is nothing. Never write "No breaking changes".

## Writing the entry

1. Start from `make release-changes`: the commits and the surfaces that changed.
2. Drop what no reader would notice. Group the rest into changes, one per thing the reader gets.
3. Give each change its area by "Choosing the area", and its kind.
4. Write Read first, then the summary, then the items.
5. Scan the titles alone. Merge any that describe the same outcome, then cut details that repeat
   the title or Read first.
6. Run `make release-notes VERSION=vX.Y.Z` and read the notes as a reader would.

## Before you finish

- [ ] The file is named for its version and has no date.
- [ ] Every item has one area and kind. No two titles cover the same change.
- [ ] Every title says what the reader gets, and every body is at most two sentences.
- [ ] Every breaking item appears once in **Read first**, with a concrete upgrade task.
- [ ] Security fixes appear under **Security** with their advisory identifiers.
- [ ] Every command, tool, key and number is checked against the code.
- [ ] Every pull request from outside the maintainers is named on the item it became.
- [ ] `go test ./internal/changelog/` passes, and `make release-notes` prints notes that read well.
