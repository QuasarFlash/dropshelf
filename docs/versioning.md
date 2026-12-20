# Versioning and release lines

How dropshelf numbers its releases, what each kind of release promises, and how to decide whether a
change ships as a patch, a minor or a major release. Refer to it when a change is ready to merge and
again when a release is cut.

## One version for everything

The server (`dropshelf-server`, the image and the Helm chart) and the CLI (`dropshelf`) carry one
version, made by one git tag: `v1.4.2` builds the image `v1.4.2`, the chart `1.4.2` and the CLI
`v1.4.2`. They are tested as a pair, and the CLI uses the server's version to tell a member when it
is out of step (`docs/deployment.md`, section 8, "The CLI follows the instance").

A release that changes nothing in the CLI still ships its archives, rebuilt with the new version. The
release notes then say "The dropshelf CLI's code is unchanged since vX", so nobody has to upgrade for
it, and the CLI's own rules below never ask them to.

Versions follow [semantic versioning](https://semver.org): `vMAJOR.MINOR.PATCH`, with an optional
pre-release suffix such as `v1.5.0-rc.1`.

## What a release line is

A **line** is a major and minor version: `v1.4` is the line holding `v1.4.0`, `v1.4.1`, `v1.4.2`.
Instances run a line, and upgrade one line at a time (the N-1 rule in `docs/deployment.md`, section
8). Within a line, every release is interchangeable with every other for anyone using it:

- a CLI from any patch of a line works with a server from any patch of the same line;
- `dropshelf upgrade` installs the newest patch of the instance's line, so a CLI fix shipped as
  `v1.4.3` reaches the members of an instance still on `v1.4.0`;
- an operator moves between patches of a line at will, forwards or back, with no migration to plan.

Everything below follows from keeping that true.

## The surfaces a version promises about

A change is judged by what it does to the things other people build on or rely on. These are
dropshelf's:

| Surface | Who depends on it |
|---|---|
| The REST API, `/api/v1` (its routes, fields, statuses, problem types) | the CLI, the dashboard, scripts and integrations |
| The MCP server's tools, their arguments and answers | agents and their hosts |
| The drop runtime, `dropshelf.js` (`dropshelf.me()`, `dropshelf.db`, `dropshelf.assets`) | every published site |
| How a published drop is served (addresses, headers, the preview host) | visitors and the sites themselves |
| The CLI's commands, flags, exit codes and `--json` output | people and CI jobs |
| A folder's `.dropshelf/` files (`link.json`, `base.json`) | every linked folder |
| Configuration keys and their `DROPSHELF_*` variables, and their defaults | operators |
| The Helm chart's values | operators |
| The database schema and its migrations | the rolling update (N-1) |
| Metric names and log fields | operators' dashboards and alerts |
| The type guides, the platform guide and the agents guide | agents, which follow them literally |

## The rules

### Patch: `v1.4.2` to `v1.4.3`

A patch fixes. It makes the software do what the line already said it does, and adds nothing anyone
could come to depend on.

- **Yes:** bug fixes, security fixes, performance work, a clearer error message, documentation and
  guide corrections, dependency updates that change no surface, a CLI fix.
- **No new surface:** no new route, field, tool, argument, runtime method, command, flag, config key
  or metric. A CLI patch must work against the line's `.0` server, so it may not use anything a later
  patch added, and the simplest way to guarantee that is that no patch adds anything.
- **No migration**, unless a security or data-loss fix cannot be made without one. Then it must be
  safe for every earlier patch of the line to run against, as the N-1 rule asks of a minor, and the
  release notes say so first.
- **A fix that changes behaviour people may rely on** (a wrong answer that scripts adapted to, a limit
  that was not enforced) is a patch only when the documented behaviour was the other one. If the
  documents said nothing, it is a minor release.
- **Never raises the minimum CLI** (`compat.MinCLI`).

### Minor: `v1.4.2` to `v1.5.0`

A minor adds. From 1.0 on, everything that worked keeps working.

- **Yes:** new features, new routes and fields, new MCP tools and optional arguments, new runtime
  methods, new CLI commands and flags, new config keys with defaults that keep today's behaviour,
  new metrics, migrations that the previous line's binary can run against (N-1).
- **Additive only (from 1.0):** a client written for `v1.4` must not notice `v1.5` except for what it
  gains. Clients ignore fields they do not know, so a new response field is additive; a new required
  request field is not.
- **Deprecations are announced here:** a minor may mark something for removal, with the
  replacement already available, and the release notes and the docs say when it goes.
- **A default that changes behaviour** (a feature switched on for everyone, a stricter limit) is a
  minor. If it can disrupt an existing workflow or silently change its result, say so in Read
  first and give the setting that restores the old behaviour.

### Major: `v1.x` to `v2.0.0` (from 1.0 on)

A major removes or breaks, and only what a minor announced at least one line before.

- Removing a route, field, tool, runtime method, command, flag or config key.
- Changing what an existing one means, its type, or a status it answers.
- A migration the previous line's binary cannot run against.
- A new API version (`/api/v2`) served beside the old one where it can be, so integrations move on
  their own schedule.

### Before 1.0

Until `v1.0.0`, the API is still being shaped, and a minor (`v0.4` to `v0.5`) may break as well as
add. The patch rules hold in full: a `v0.4.x` patch adds and breaks nothing. What changes is only
what a minor may do, and every break is listed first in its release notes with what to do about it.
The CLI is expected to be on the instance's minor line, which is what its hint and `dropshelf
upgrade` arrange.

## Deciding, change by change

Ask in this order, and stop at the first yes:

1. **Does it remove or change the meaning of anything in the surfaces table?** Major (from 1.0), or
   a minor listed as breaking before 1.0. If it can be done additively instead, do that.
2. **Does it add anything to the surfaces table, change a default, or need a migration?** Minor.
3. **Otherwise** it is a fix, and ships in the next patch of every line that needs it.

Some cases, decided:

| Change | Release |
|---|---|
| A crash in `dropshelf pull` on a renamed file | patch |
| `dropshelf push` printing the wrong count of left-out paths | patch |
| A new optional flag on an existing command | minor |
| A new field in a version's answer | minor |
| Renaming that field | major (from 1.0); before 1.0, a minor listed as breaking |
| A new MCP tool | minor |
| An MCP tool's description rewritten to steer agents better, arguments unchanged | patch |
| A new config key, off by default | minor |
| Turning an existing feature on by default | minor, first in the notes, with the key to turn it off |
| Lowering a default limit | minor, first in the notes |
| Enforcing a limit the docs already stated but the code ignored | patch |
| A new column with a default, read and written by the new binary only | minor (N-1 safe) |
| Dropping a column | major, after a minor stopped using it |
| A security fix that changes an answer from 200 to 403 for a case that should never have been allowed | patch, called out first in the notes |
| A dependency bump with no surface change | patch |
| A new platform for the CLI archives | minor |
| A guide correction that changes what agents are told to do | minor if it relies on a new surface, else patch |

## Release branches and backports

New work lands on `main`. A minor is tagged from `main` (`v1.5.0`), and patches to the newest line
are tagged from `main` too while nothing for the next minor has landed.

When a fix is needed on a line that `main` has moved past, branch `release/v1.4` from the line's
newest tag, cherry-pick the fix, and tag `v1.4.3` from the branch. Backport to:

- **the newest line:** every fix;
- **the previous line:** security fixes, data-loss fixes, and fixes to anything that stops a member
  working (the CLI unable to push, an instance unable to start). Instances upgrade one line at a
  time, so the previous line is where a cautious operator is;
- **older lines:** security fixes only, while we have said we support them.

A backport is the newest release of its line but not the newest release. The release workflow knows
this: only the highest release tag moves the image's `:latest` and becomes GitHub's latest release,
which `dropshelf upgrade --latest` and the release list are read from.

## The minimum CLI

`compat.MinCLI` is the oldest CLI a server accepts; below it the server answers 426 and tells the
member to run `dropshelf upgrade`. Raise it only in a minor or major, only when that release's API
change would make an older CLI do harm (write wrong data, lose a file) rather than merely fail, and
say so in the release notes. A CLI that merely lacks a newer command needs no minimum: the command it
does not have is the only thing it cannot do.

## Pre-releases

`vX.Y.Z-rc.N` builds and publishes everything under its own name, never `:latest`, never GitHub's
latest release, and never appears in the release list `dropshelf upgrade` chooses from. It is
installed only when named (`dropshelf upgrade --to v1.5.0-rc.1`).

## Release checklist

1. Classify every change since the last tag with the rules above; the release is the largest of them.
   `make release-changes` lists the commits and how much each surface changed.
2. Write the release's entry in `docs/changelog/X.Y.Z.json`. Give each main change one area and
   one kind. The website's changelog and the notes on the GitHub release are both written from it.
   `make release-notes VERSION=vX.Y.Z` prints the notes.
3. File security fixes under `security` with their advisory identifiers. Mark each breaking item
   with `"breaking": true`. Check [Read first](../contributing/release/entry.md#read-first)
   for those items and any other upgrade tasks. Say what the reader needs to do.
4. Decide whether `compat.MinCLI` moves, and say so either way when the API changed.
5. For a patch on an older line: tag it from `release/vX.Y`, not from `main`.
6. Tag, and let the release workflow publish the image, the chart, the signed CLI archives and the
   notes.

The [release guide](../contributing/release/README.md) covers the full procedure, including how
to write the changelog entry.
