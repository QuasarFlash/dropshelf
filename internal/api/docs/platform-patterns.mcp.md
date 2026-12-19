# Platform patterns

A drop is static files. Its page can still know its visitor, store and sync documents, take uploads
and read the company's data, through one module every drop serves. This is the short start for work
with the dropshelf tools: five patterns and the rules that bite.

`get_platform_guide` with `section` is the full reference, one section at a time. The text in front
of this one says what this instance has switched on and its limits: where the database or uploads
are off, their calls answer 404. Read a section for paging, a query's parameter types and changing
the shape of stored documents.

```js
import dropshelf from '/_dropshelf/dropshelf.js';
const me = await dropshelf.me();   // { id, email, name, picture?, avatarUrl, admin, canEdit }
```

## One document per member, with a live tally

A vote, a sign-up, an RSVP: each member has one document, under their own id.

```js
const votes = dropshelf.db.collection('votes');
await votes.put(me.id, { place: 'Pho House' });          // creates it, or replaces the member's own
await votes.delete(me.id);                               // takes it back
votes.sync({ onChange: async (docs) => {
  const mine = docs.filter((d) => d.id === d.createdBy); // count only a member's own document
  const people = await dropshelf.users(mine.map((d) => d.createdBy)); // { id: { name, picture?, avatarUrl } }
  render(mine, people);
}, onError: (err) => showError(err) });
```

A stored document is your fields beside the ones the server sets:

```json
{ "id": "01J8...", "rev": 412, "place": "Pho House",
  "createdBy": "01J7...", "updatedBy": "01J7...",
  "createdAt": "2026-11-24T19:59:03.120Z", "updatedAt": "2026-11-24T19:59:03.120Z" }
```

- `rev` grows with every write on the instance, so a first document can carry a high one.
- `sync` calls `onChange` when the first list has loaded, with an empty array when there is nothing,
  and again after every change, in every open tab. It returns a function that stops it.
- `sync` takes `where`, `orderBy` and `order` as `list` does, and keeps that order on every later
  change, oldest first when you ask for none. `orderBy` is a field of your own, or `createdAt`,
  `updatedAt` or `rev`, which the server sets: `orderBy: 'createdAt', order: 'desc'` is newest
  first. It loads every document that matches and takes no `limit`: for a long list shown a page at
  a time, read the full reference's section on sync.
- A member's picture is `avatarUrl ?? picture`. `avatarUrl` is `null` when they uploaded none.
- This collection needs no sharing.

## A list everyone edits

A checklist, a board: any visitor changes any document. By default only a document's creator and the
drop's owner, editors and admins may change it, so share the collection before anyone opens the
page. A page cannot share it. A new drop starts as a draft, which is when to share:

1. `write_drop_files` makes the drop and a draft.
2. `share_collection` with the collection's name shares it.
3. `fetch_from_drop` with `version` reads the draft's preview, to check it.
4. `publish_version` puts the draft live.

A drop that is already live needs only `share_collection`.

```js
const items = dropshelf.db.collection('items');
await items.create({ text: 'Tag the release', done: false });
await items.patch(id, { done: true });                   // merges; a key set to null is removed
await items.delete(id);
items.sync({ onChange: render, onError: showError });
```

Show the edit controls to every visitor. `updatedBy` says who changed a document last. A document
under a member's own id stays that member's even in a shared collection, so give a shared list's
documents ids of their own.

## A photo with its document

An uploaded file is an asset. A document names it by id, and the page builds its address.

```js
const photos = dropshelf.db.collection('photos');
const f = await dropshelf.assets.upload(file, { onProgress: (p) => bar.value = p }); // p is 0 to 1
try {
  await photos.create({ asset: f.id, caption: captionInput.value });
} catch (err) {
  await dropshelf.assets.delete(f.id);                   // no document, so no orphan
  throw err;
}
photos.sync({ orderBy: 'createdAt', order: 'desc', onChange: render, onError: showError }); // newest first
img.src = dropshelf.assets.url(doc.asset);                // in render, for each doc
// To remove one: the document first, then the asset.
await photos.delete(doc.id);
await dropshelf.assets.delete(doc.asset);
```

An asset follows the rule of a document: its uploader, the drop's owner, an editor or an admin may
delete it, and sharing a collection does not change that.

## A control only some visitors may use

```js
deleteButton.hidden = !(doc.createdBy === me.id || me.canEdit);
```

`me.canEdit` is true for the drop's owner, an editor and an admin, who may change what others
stored. It is a hint for what to show: the drop's host decides every change when it is made.

## Live company data

A dashboard, a report, a tracker: the page reads a database or an MCP server an admin connected,
through a query declared in the drop's files and called by its name. `list_sources` lists what this
instance has, `describe_source` shows a source's tables or tools, and `run_query` tries a query
before you write it down.

```yaml
# _dropshelf/queries.yaml
queries:
  daily_signups:
    source: warehouse
    sql: |
      SELECT day, channel, signups FROM marketing.daily_signups
      WHERE day >= :from ORDER BY day
    params:
      from: { type: date }
    cache: 5m                        # optional; never below the source's minimum
  open_issues:
    source: tracker                  # an MCP server: a tool call in place of SQL
    tool: list_issues
    args: { status: open }
```

```js
const res = await dropshelf.connect('warehouse').run('daily_signups', { from: '2026-11-01' });
render(res.objects());               // [{ day, channel, signups }, ...]
const issues = await dropshelf.connect('tracker').run('open_issues');
show(issues.result);                 // what the tool returned
updated.textContent = new Date(res.fetchedAt).toLocaleString();
```

- Answers are cached, and `fetchedAt` says when they were read. Run the query again on a timer when
  the page must stay current.
- A query on a database runs under the publisher's grant, so everyone who can open the drop sees its
  answer. A query on an MCP server runs with each visitor's own connection.
- A query can also read the drop's own documents, with no source: `collection: votes` and
  `count: true` count a collection for the page and for a member's agent that asks.
  `get_platform_guide` with section `documents` has its keys.
- Never copy the data into the page instead: it goes stale, and shows every visitor what only you
  may see.
- `fetch_from_drop` with the path `/_dropshelf/connect/warehouse/daily_signups?from=2026-11-01`
  runs a deployed query as the page does.

## The rules that bite

- Only a document's creator, the drop's owner, an editor or an admin may change or delete it, unless
  its collection is shared. A document under a member's own id stays theirs even then.
- One document per member holds only if the page counts it that way: tally the documents whose `id`
  equals their `createdBy`.
- Put names and every stored value into the page with `textContent`, never `innerHTML`.
- Store an asset's id in a document, never its URL: any member can write any string there.
- A failed call throws an error with `status` (the HTTP status), `title` and `detail`. Show
  `detail`.
- A draft's preview reads and writes the drop's live data. Mark test entries, remove them, and say
  what you added or deleted.
- Before a version that changes the shape of stored documents, keep the data: page through each
  collection with `list_documents`.
- A write with `import_collection`, `delete_documents` or `wipe_collection` reaches open pages as a
  reset: `sync` lists again after a pause of up to 10 seconds, and a page that uses `subscribe`
  lists again in `onReset`. A page's own write, and one sent with `fetch_from_drop`, arrives at
  once.

## The calls

- `dropshelf.me()`, `dropshelf.users(ids)`, `dropshelf.limits()`.
- A collection, `dropshelf.db.collection(name)`: `create(data, { id })`, `get(id)`, `put(id, data)`,
  `patch(id, merge)`, `delete(id)`, `list({ where, orderBy, order, limit, after })`,
  `sync({ where, orderBy, order, onChange, onError })`,
  `subscribe({ where, onReady, onChange, onDelete, onReset, onError })`.
- `dropshelf.assets`: `upload(file, { name, onProgress })`, `list(params)`, `delete(id)`, `url(id)`.
- A source, `dropshelf.connect(source)`: `run(name, params)`, whose answer has `objects()`.

To check a page's calls without a browser, `fetch_from_drop` with the path `/_dropshelf/me` or
`/_dropshelf/db/<collection>` sends the same request as you, and with `version` to a draft's
preview. `get_platform_guide` with section `routes` lists the request behind every call. Nothing
runs the page's script, so say what you could not test. With a browser of your own,
`get_browser_link` answers a one-time link that signs it in to the drop, so you can see the page run.
