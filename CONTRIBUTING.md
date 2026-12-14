# Contributing to dropshelf

Issues and pull requests are welcome. For anything larger than a small fix, open an issue first so
we can agree on the shape before you write the code. Security problems go through
[SECURITY.md](SECURITY.md), not a public issue.

To report a bug, paste the output of `dropshelf-server doctor`, or `dropshelf doctor` for a CLI or
agent problem, into the issue. Make a support bundle only when a maintainer asks for one, and never
attach it to a public issue. [Report a problem](https://dropshelf.ai/docs/self-host/operate/report-a-problem)
explains both.

For documentation changes, follow the [docs guide](contributing/docs-style/README.md).
For versions, changelog entries and tags, follow the [release guide](contributing/release/README.md).

## Getting set up

Go, the Makefile and Docker for the Compose stack's Postgres are all a backend contributor needs:
`make test`, `make run`, `make dev` and `make smoke` run against it, so `make compose-backends`
first. The dashboard is a separate npm project under `web/`, and the Go build does not depend on it:
when `internal/web/dist` holds no build, the binary serves a committed placeholder page that says to
run `make web`, so a checkout where nobody has ever run Node still builds, tests and lints.

## Make targets

| Target | What it does |
| --- | --- |
| `make dev` | The Go server on 8080 against the Compose Postgres (`make compose-backends` first) with local files, plus Vite on 5173. Open <http://drop.localhost:5173>; Vite proxies `/api`, `/auth`, `/docs`, `/openapi.json` and `/llms.txt` to the Go side and rewrites `Origin` so the CSRF rule holds. |
| `make test` | `go test ./... -race`, using Go's test cache, so only packages whose code changed run again; `go clean -testcache` forces a full run. Needs the Compose stack's Postgres, `make compose-backends` first; every store-backed test runs on a schema of its own there. No browser. |
| `make lint` | `golangci-lint` at the version the Makefile pins, installed if missing. |
| `make cli-dist` | The CLI's release archives in `dist/cli/`, for every platform a release ships, with `SHA256SUMS`, signed into `SHA256SUMS.sig` when `DROPSHELF_RELEASE_SIGNING_KEY` holds the release key. |
| `make release-key` | Prints a new release signing key pair. Once, before the first release, run it twice: both public keys go into `release.TrustedKeys` (`internal/release/release.go`), the first private key into the repository secret `DROPSHELF_RELEASE_SIGNING_KEY`, and the second, the spare, offline. The release workflow refuses to publish a CLI whose `SHA256SUMS` no trusted key signed. |
| `make release-changes` | What changed since the newest release: the commits, then each surface a version promises about with how much of it changed. `SINCE=vX.Y.Z` compares with another tag. |
| `make release-notes VERSION=vX.Y.Z` | That release's notes, written from its file in `docs/changelog/`, after checking every release file. The release workflow publishes the same text. |
| `make web-test` | The dashboard's Vitest suite. |
| `make web-lint` | `oxlint --deny-warnings` with the `jsx-a11y` plugin, then `tsc -b --noEmit`. |
| `make e2e` | Playwright against a running `dex` stack, on Chromium and Firefox. Run `make compose-dex` first. |
| `make load` | The k6 acceptance gate against a running `dex` stack. |
| `make load-data` | An on-demand load run on the paths that reach Postgres, on a stack of its own (the Compose project `dropshelf-load`, on ports 18080, 19090 and 15432), so it can run beside a development stack. It seeds 1,000 members and 10,000 drops once, then for `LOAD_MINUTES` (5) runs five kinds of user at `LOAD_SCALE` (1) times the mix in `test/load/data.js`, holds `LOAD_STREAMS` (2000) change streams open, and records the server and Postgres meanwhile, with `LOAD_PG_DELAY_MS` (1) added to each database round trip. It asserts nothing about speed: read `test/load/results/<run>/summary.md`. |
| `make load-data-down` | Removes that stack and everything the run seeded. |
| `make smoke` | A whole deploy-and-serve cycle against a locally built binary, with curl, on a schema of its own on the Compose Postgres (`make compose-backends` first). |
| `make image` | The distroless image for the local platform. |
| `make chart-lint` | `helm lint` over the chart, the deployment values asserted in what its defaults render, then every render the chart must refuse, each of which has to fail with its own message. |
| `make chart-install` | Installs the chart on a kind cluster named `dropshelf` with `ct install`, runs `helm test` and uninstalls, after `make image IMAGE=ghcr.io/dropshelf/dropshelf VERSION=ci`. Needs chart-testing's `/etc/ct` files; the Makefile says how a laptop gets them. |
| `make chart-package` | Packages the chart for `VERSION`, a git tag, with `IMAGE` as its `image.repository`, into `CHART_DIST`. |
| `make chart-push` | Packages the chart, then pushes it to the OCI registry beside the image. The release workflow's target. |
| `make chart-verify` | Reads a chart back, the published one or `CHART_REF`, and fails unless its version, `appVersion` and `image.repository` match `VERSION` and `IMAGE`. |
| `make openapi-check` | Regenerates `api/openapi.yaml` and fails if the checked-in copy moved. After `make openapi`, run `make web-api-types` and `make client-types` too. |
| `make web-api-types` | Regenerates the dashboard's API types, `web/src/api/schema.d.ts`, from `api/openapi.yaml` with openapi-typescript. |
| `make web-api-types-check` | Regenerates those types and fails if the checked-in copy moved. |
| `make client-types` | Regenerates the CLI client's API types, `internal/client/types.gen.go`, from `api/openapi.yaml`. |
| `make client-types-check` | Regenerates those types and fails if the checked-in copy moved. |

## Pinned toolchains

Two toolchains are pinned, and the pin is the point in both cases.

**Go.** `go.mod` carries a `toolchain` directive naming a full patch version, the Dockerfile's build
stage names the same patch, and `internal/toolchaincheck` fails `make test` if the two ever disagree
or if a workflow overrides either. So `make test` and CI run on the pinned toolchain rather than on
whatever Go a contributor happens to have, which means a contributor with an older Go will see it
download one. Moving the pin is two edits, `go.mod` and the Dockerfile, plus a passing `make test`.
It is worth moving promptly: the toolchain the pipeline used before the pin existed carried 24
standard-library vulnerabilities, all of them fixed in patches that had already been released, so a
stale pin is the failure mode here and a fresh one is not. `make vulncheck` scans the pinned
toolchain deliberately, because that is the toolchain that ships.

**Node.** The dashboard's line is named in `web/package.json`'s `engines` entry and promoted from a
warning to an `npm ci` failure by `web/.npmrc`'s `engine-strict=true`, and the Dockerfile's web stage
and CI's web job use the same major. `engines` on its own is only a warning, which is exactly the
quiet drift the pin exists to prevent.

## Before you open a pull request

- `make test`, `make lint`, and for dashboard changes `make web-test` and `make web-lint`, pass.
- A change to the API regenerates `api/openapi.yaml` with `make openapi`, then the types with
  `make web-api-types` and `make client-types`; CI checks all three.
- A change people will notice comes with the matching change to `docs/`.

Some code comments cite a design by its date and section. Those design documents are not part of
the repository; what was decided is in the code, its tests and the commit history.
