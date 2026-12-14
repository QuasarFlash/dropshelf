# Docs style

The docs site (`dropshelf.ai/docs`, repo `dropshelf-web`) renders what this repository holds. This
repository is the source: hand-written pages live in `docs/` as MDX, and generated reference
(`api/openapi.yaml`, `api/mcp.json`, `api/config.json`, `api/chart.json`, `api/cli.json`) comes from
code.
`dropshelf-web/scripts/sync-core.mjs` copies both at a pinned commit. So a change to behaviour and the
page that describes it go in the same commit, here.

The structure follows the Diataxis framework, and the house style draws on the GitLab, Google and
Kubernetes style guides.

## 1. Every page is one type

| Type | Reader asks | Title | Leaves out |
| --- | --- | --- | --- |
| Tutorial | "Teach me" | Verb phrase: "Publish your first drop" | Choices, explanation, every option |
| How-to | "How do I...?" | Bare verb: "Install with Helm", "Rotate secrets" | Concepts, history, every option |
| Concept | "What is it, and why?" | Noun: "Retention", "Drop hosts" | Steps, settings tables |
| Reference | "What exactly?" | Noun: "Configuration", "Helm chart values" | Instructions, opinion |
| Troubleshooting | "Why is it failing?" | "Troubleshoot <area>" | Anything not tied to a symptom |

A page that mixes types splits. The usual splits: a guide with a command table becomes a how-to plus a
reference; a task with a paragraph of internals becomes the task plus one sentence linking the concept
page. Use the [page templates](templates.md) for each type.

## 2. Where a page goes

Three tabs on the site. A new page fits one group; if it fits none, ask before adding a group.

- **Docs**
  - *Get started*: what dropshelf is (home, with cards for publishing, running and connecting an
    agent), Quickstart, Concepts.
  - *Use dropshelf* (members): publish, versions and drafts, sharing, comments and change requests,
    retention and Forever, profiles, tokens, company data in a drop.
  - *Agents and automation*: connect an agent, the CLI guide, publish from CI, build on the drop
    platform.
- **Self-host**
  - *Plan and install*: requirements, install with Helm, single host, production checklist.
  - *Configure*: identity provider, object storage, domains and TLS, turning features on, limits and
    retention presets.
  - *Operate*: administration, upgrade, back up and restore, rotate secrets, monitor, troubleshoot,
    report a problem, uninstall.
- **Reference**: configuration, Helm chart values, CLI commands, REST API, MCP, in-page JavaScript
  API, limits, glossary.
- **Project** pages (linked from the footer and home): how dropshelf works, security model,
  versions and upgrades policy, changelog.

Members' pages and operators' pages stay apart: a member page never asks the reader to edit config,
it says "an admin turns this on" and links the Self-host page.

## 3. Generated reference

- The source of a reference page is code: an OpenAPI description, an MCP tool definition, a config
  field's doc, a `values.yaml` comment, a CLI flag's usage text. Fix the text there, never in a copy.
- Write those strings in this house style too: they appear on the site word for word.
- Where each reference comes from, and the make target that regenerates it (CI fails on drift):

  | Reference | Source | Target |
  | --- | --- | --- |
  | Configuration (`api/config.json`) | The doc comment above each field in `internal/config`; defaults from `Default()`, required from `Validate`, secrets from `Redacted()` | `make config-docs` |
  | Helm values (`api/chart.json`, `values.schema.json`) | The `# --` comments in `charts/dropshelf/values.yaml`, and `charts/dropshelf/examples/*.yaml` | `make chart-docs` |
  | CLI (`api/cli.json`) | The command table, summaries and flag usage strings in `internal/cli`; exit code meanings in `reference.go` | `make cli-docs` |
  | REST (`api/openapi.yaml`) | The route table | `make openapi` |
  | MCP (`api/mcp.json`) | The tool definitions | `make mcp` |

- `values.yaml`: the `# --` lines directly above a key are its published description, optionally
  opening with a type, `(object)` for a free-form map or `(integer or string)`. Plain comments
  **above** the `# --` line are maintainer notes and are not published. A key with no `# --` line
  fails `make chart-docs`. Each example file opens with a comment: the first line is its title.
- Config fields: the doc comment above the field is published; a trailing comment on the field's
  line is a maintainer note. Do not repeat the default or the variable name in the description:
  the reference shows them in their own columns. A field without a doc comment fails
  `make config-docs`.
- A hand-written reference page pulls a generated section in with a placeholder the site expands at
  build time: `<ConfigReference />`, `<HelmExamples />`, `<HelmValues />`, `<CliReference />`. Keep
  the page's own prose to what the tables cannot say (how the source is read, precedence, rules).
- Reference tables use the columns Key, Type, Default, Description. "required" goes in the Default
  column, secrets are marked, every description is one sentence.
- Hand-written overview pages sit above generated ones. REST overview order: base URL,
  authentication, errors, pagination, limits, versioning.

## 4. House style

**Page level**

1. One type per page (section 1).
2. The first one or two sentences say what the page covers and who it is for. Every page stands
   alone: it names dropshelf and never says "as above" or "the previous page".
3. Every page has a front-matter `description`, one sentence.
4. No "Overview", "Introduction" or "How it works" as a title.
5. How-tos and tutorials end with **Next steps**, at most five links.
6. Present behaviour only. No history ("it used to", "now called", "renamed from") and no roadmap
   ("planned", "not yet", "v0 has no..."). History goes to the changelog, plans to
   an issue. A renamed key that the server rejects is a
   troubleshooting entry, not a paragraph in a guide.
7. Internals get one sentence and a link to the concept page, not a paragraph inside a task. Cache
   lifetimes, transactions and replica behaviour belong in "How dropshelf works" unless the reader
   must act on them.

**Sentences**

8. British spelling, lowercase dropshelf, no em-dashes.
9. One idea per sentence, about 25 words at most. A sentence with three facts becomes two or three.
10. Paragraphs of five sentences at most. A heading every three to five paragraphs. H2 and H3 only,
    sentence case, never numbered ("## 6. Configuration" is wrong).
11. Present tense, active voice. "You" for the reader, the imperative in steps. No "we", "let's" or
    "please".
12. Goal or condition first: "To keep a drop, set its retention to Forever."
13. Say why next to how, in one sentence, not a paragraph.
14. Never write: simply, just, easy, obviously, in order to, e.g., i.e.

**Elements**

15. Numbered steps only when order matters. One action per step, then its result.
16. Prerequisites as a list before the steps.
17. A table when each item has three or more attributes, otherwise a list. Introduce both with a
    sentence ending in a colon.
18. Callouts: a warning for data loss or something irreversible, a note rarely. Never two in a row,
    never a step inside one. Write them as `<Callout type="warn">...</Callout>` (or `type="info"`).
19. Every code block is introduced by a sentence and copies as is, with no `$` prompt. Output goes
    in its own `text` block.
20. Placeholders as `<lowercase-name>`, explained after the block when not obvious. Domains are
    `example.com` and `drop.example.com`; people are fictional and varied.
21. UI labels in bold exactly as on screen; paths as **Admin > Users**. Do not transcribe hints,
    empty states or error text the reader sees on screen anyway. The exception is a troubleshooting
    entry for that message.
22. Code font for commands, flags, keys, paths and values.
23. Real commands with real output, and numbers for every limit ("up to 5 MB per call", never "large
    files").

**Words**

24. One term per thing, from the glossary, never alternated: drop (never site, app or page), version
    (on member pages), deploy (only where the API or config says deploy), member, admin, owner,
    Forever, Storage, "no limit". Define a term at its first use on each page or link the glossary.
25. Link text names the destination. No "click here", no bare URLs, no links in headings.

## 5. Before you finish

- [ ] The page is one type and follows its template.
- [ ] It sits in the group section 2 names, and its `meta.json` lists it.
- [ ] No sentence carries three or more facts; no paragraph runs past five sentences.
- [ ] No history, no roadmap, no transcribed UI text, no internals beyond one linked sentence.
- [ ] Every command, flag, key, default and number is checked against the code in this commit.
- [ ] Generated text was fixed at its source, and the generator and its drift check were run
      (`make openapi`, `make mcp`, `make config-docs`, `make chart-docs`, `make cli-docs`).
- [ ] No em-dashes and no banned words: `grep -nE '—|\b(simply|just|easy|obviously|in order to)\b|e\.g\.|i\.e\.'`.
- [ ] In `dropshelf-web`: `npm run sync-core`, `npm run check`, `npm run build`, and a look at the
      page in the browser.
