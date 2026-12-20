# Release

A release of dropshelf is one git tag. The tag builds the image, the chart and the CLI, and
publishes the notes. Follow this procedure to prepare a release, get approval and publish it.

Read each of these files when you reach the relevant step.

- The [versioning policy](../../docs/versioning.md) defines what a patch, a minor and a major may change.
- The [changelog guide](entry.md) covers the entry format, areas, kinds and tone.
- The [release workflow](../../.github/workflows/release.yml) shows what a tag publishes.

## How a release is written about

Write each release once in `docs/changelog/<version>.json`. Give each main change one area and
one kind (new, improved, fixed). Use the `security` area for security fixes. Mark breaking
items with `"breaking": true` so they also appear in **Read first**. The same file supplies
the GitHub notes and the website changelog.

| What the reader sees | Made from the file by |
| --- | --- |
| The notes on the GitHub release | `internal/changelog`, run by the release workflow |
| The changelog at `dropshelf.ai/changelog`, its Markdown copy and its feed | the website, which copies the files at the commit it pins |

So nobody writes release notes by hand, and the notes and the changelog cannot disagree. To change
what either says, change the file. The file carries no date: a release's date is its tag's, and the
website reads it from the tag.

## The procedure

When someone asks for a release, do steps 1 to 3 without stopping, then stop at step 4. Nothing is
committed, pushed or tagged before they have said yes to the proposal.

### 1. See where things stand

```bash
git fetch origin --tags
git status -sb
make release-changes
```

- Release from `main`, with a clean working tree that matches `origin/main`. A patch to an older
  line is tagged from `release/vX.Y` instead (`docs/versioning.md`, "Release branches and
  backports").
- The newest commit must have passed CI: `gh run list --branch main --workflow ci.yml --limit 1`.
  If it has not, say so and stop.
- `make release-changes` lists the commits since the newest release, then each surface a version
  promises about with how much of it changed. With no release yet, it says so: the first release is
  the whole product.

### 2. Decide the version

Classify every change by `docs/versioning.md`, "Deciding, change by change". The release is the
largest of them.

- Read the diff of every surface `make release-changes` shows as changed. A surface that changed
  decides the release, and a commit subject does not: read
  `git diff <last tag> HEAD -- api/openapi.yaml` and its neighbours.
- A patch changes no surface. If the only changes are fixes but a surface gained something, it is a
  minor.
- Before 1.0, a change that removes or changes the meaning of something is a minor that is listed
  as breaking. From 1.0 it is a major.
- Decide whether `compat.MinCLI` moves ("The minimum CLI" in the same file). Say so either way when
  the API changed.

If nothing a reader would notice changed, say that there is nothing to release, and stop.

### 3. Draft the entry and read its notes

Write `docs/changelog/<version>.json` using the [changelog guide](entry.md). Read the titles
together. Merge related changes, fold useful details into the body and cut minor polish.
File security fixes under **Security** with every advisory identifier. Check that each item
marked **Breaking** says how to adapt. Use [Read first](entry.md#read-first) for what an operator or
someone maintaining an integration needs to check, change or plan before upgrading. If a
change can safely wait until after the upgrade, keep it in the regular items or leave it out.
Then print the notes the release will carry.

```bash
make release-notes VERSION=vX.Y.Z
```

It checks every release file first and refuses a file with a mistake. Check every command, tool,
key and number in the entry against the code, not from memory. The notes thank the people of the
release's pull requests ([Credit](entry.md#credit)): name each pull request from outside the
maintainers on its item, and read whose names the command says are thanked only in the closing line.

### 4. Propose, and wait

Show the person, in this order:

1. **The version, and why.** One line, then the changes that decided it, each with its class. If a
   surface changed in a way that could be read two ways, say which way you read it.
2. **[Read first](entry.md#read-first)**, if there are upgrade actions. Show what changes and
   what the reader should do about it.
3. **The entry**, as a table with the area, kind, breaking flag, title and body.
4. **The notes**, as `make release-notes` printed them.
5. **What a yes does:** commits the entry to `main`, pushes it, tags `vX.Y.Z` and pushes the tag,
   which publishes the image, the chart, the CLI and the notes. A published tag is never moved.

Then stop. Apply what they change to the file, print the notes again, and ask again. A yes to an
earlier draft is not a yes to a changed one.

### 5. Commit, then tag a commit CI has passed

```bash
go test ./internal/changelog/
git add docs/changelog/X.Y.Z.json
git commit -m "changelog: vX.Y.Z"
git push origin main
gh run watch "$(gh run list --branch main --workflow ci.yml --limit 1 --json databaseId --jq '.[0].databaseId')" --exit-status
```

The entry goes in a commit of its own, with nothing else. Tag only when that commit's CI run is
green:

```bash
git tag -a vX.Y.Z -m vX.Y.Z
git push origin vX.Y.Z
```

The tag is annotated and its message is the version. Its date becomes the release's date.

### 6. Watch the release run

```bash
gh run watch "$(gh run list --workflow release.yml --limit 1 --json databaseId --jq '.[0].databaseId')" --exit-status
gh release view vX.Y.Z
```

- The run publishes the image, then the chart, then the CLI archives and the notes. When it is
  green, read the release: its notes must be the entry's, and a line at the top says so when the
  CLI's code is unchanged since the last release.
- If a job fails, read its log and report what failed. Run it again when the cause was outside the
  code (`gh run rerun <id> --failed`): every job is safe to repeat.
- Never delete or move a tag that was pushed. If the code needs a fix, the fix is the next patch.
- If the notes are GitHub's generated list, the tag had no sound entry. Add it on `main`, then
  `make release-notes VERSION=vX.Y.Z | gh release edit vX.Y.Z --notes-file -`.

### 7. Offer to move the website

The website pins a commit of this repository and copies its docs, reference and changelog from
there. Until it moves, `dropshelf.ai` describes the release before. When the release run is green,
offer to move it, and do it only on a yes. In the website's repository, `dropshelf-web`, beside
this one:

```bash
npm run release -- vX.Y.Z
```

That pins the tag's commit, copies the docs, the reference and the changelog entries with each
release's date from its tag, sets the version the site names, and runs the site's checks and its
build. It commits nothing. Read the diff, commit it there, and ask before pushing to that
repository's `main`: a push deploys the site.

### 8. Report

Say what was released and where it is: the release's address, the image tag, the chart version, and
whether the website has moved. Say plainly anything that did not happen.

## A release candidate

A candidate, `vX.Y.Z-rc.N`, is tagged the same way and gets no entry: the changelog lists releases
only. The workflow publishes it under its own name, marks it a pre-release, and gives it GitHub's
generated notes. The website does not move for a candidate.

Write the release's entry while its candidates are out, so that the final tag only needs step 5.

## A patch to an older line

Tag it from `release/vX.Y`, with its entry committed on that branch. Add the same file to `main`
too: the website copies the entries from the commit it pins, which is on `main`.

## Before you finish

- [ ] The version follows from the changes by `docs/versioning.md`, and the proposal said why.
- [ ] Each title covers a distinct change that matters to readers. Related details share a body.
- [ ] [Read first](entry.md#read-first) covers every upgrade task and omits routine changes.
- [ ] Every command, tool, key and number was checked against the code at the tag.
- [ ] The person saw the entry and the notes, and said yes to the version they were shown.
- [ ] The tag is on a commit CI passed, and the release run is green.
- [ ] The release's notes are the entry's, not a generated list.
- [ ] The website was offered, and the report says whether it moved.
