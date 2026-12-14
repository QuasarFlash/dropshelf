GO      ?= go
# The linter is pinned so a fresh clone, a laptop with an older binary already on PATH and CI all
# report the same findings. GOLANGCI_LINT is an absolute path, not a bare command name, so make
# invokes the pinned copy directly instead of resolving "golangci-lint" through PATH.
#
# GOLANGCI_LINT's default mirrors go install's own placement rule (GOBIN if set, else GOPATH/bin),
# so the directory the lint target installs into and the one it runs from can never disagree, even
# on a machine where GOBIN is set to something other than GOPATH/bin. If GOLANGCI_LINT is overridden
# instead (on the command line or in the environment), it names a binary the caller already manages:
# the lint target runs it as given and skips the install step, rather than guessing where a binary
# it did not place there should be (re)installed.
GOLANGCI_LINT_VERSION ?= v2.13.2
_GOLANGCI_LINT_GOBIN := $(shell $(GO) env GOBIN)
ifeq ($(strip $(_GOLANGCI_LINT_GOBIN)),)
_GOLANGCI_LINT_GOBIN := $(shell $(GO) env GOPATH)/bin
endif
GOLANGCI_LINT ?= $(_GOLANGCI_LINT_GOBIN)/golangci-lint
# yes only when GOLANGCI_LINT is still the computed default above (origin "file"); anything else
# means the caller overrode it.
GOLANGCI_LINT_INSTALL := $(if $(filter file,$(origin GOLANGCI_LINT)),yes,no)
# govulncheck is pinned for the same reason the linter is, and it is a sharper one: an unpinned
# @latest makes every CI run depend on whatever was published that morning, so a release of the tool
# can turn a branch red without a line of this repository changing. The pin lives here, beside the
# linter's, because these two lines are the whole of this repository's tool versions and a human
# bumping one will see the other. Dependabot cannot read a "go run" pin; putting govulncheck in
# go.mod as a tool dependency would let it, at the cost of dragging that tool's module graph into
# the Dockerfile's "go mod download" layer, which is not a trade worth making for a monthly bump.
GOVULNCHECK_VERSION ?= v1.7.0
# VERSION and COMMIT are what "dropshelf-server version" reports. They are derived from git here so a local
# build and an image built from the same checkout agree, and both are overridable: the image build
# has no repository to ask, because .dockerignore excludes .git, so it receives them as build args.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
IMAGE   ?= ghcr.io/dropshelf/dropshelf
LDFLAGS := -X github.com/dropshelf/dropshelf/internal/version.Version=$(VERSION) \
           -X github.com/dropshelf/dropshelf/internal/version.Commit=$(COMMIT)

# WEB is the dashboard's own project. Nothing in the Go build depends on the targets below: when
# internal/web/dist holds no build, internal/web serves a committed placeholder page that says to run
# make web, so a checkout where nobody has ever run Node still builds, tests and lints.
#
# Every target here has to be phony, web most of all: a directory of that name exists, so make would
# otherwise decide the target was already up to date and run nothing.
WEB := web

# The Compose stack in deploy/compose. Its .env carries the project name and the default profile,
# and Compose loads that file on its own because the project directory is the directory of the first
# -f argument.
#
# The container always listens on 8080 and 9090. The two variables below say only where the host
# publishes them, and DROPSHELF_HOST_PORT also becomes the port in server.publicBaseURL, so a stack
# moved off 8080 still agrees with itself. Their defaults are the spec 13.3 values, and the compose
# file carries the same defaults for a plain docker compose invocation; override them on the command
# line or through the environment on a machine where something already holds 8080.
DROPSHELF_HOST_PORT         ?= 8080
DROPSHELF_METRICS_HOST_PORT ?= 9090
COMPOSE_PORTS := DROPSHELF_HOST_PORT=$(DROPSHELF_HOST_PORT) DROPSHELF_METRICS_HOST_PORT=$(DROPSHELF_METRICS_HOST_PORT)
# DEX_CONFIG_SUM is the checksum of Dex's configuration, which the compose file puts on the dex
# service as a label, so that compose-dex recreates Dex when dex.yaml changed. cksum is POSIX, so the
# same line works on macOS and on the Linux runners.
DEX_CONFIG_SUM := $(shell cksum < deploy/compose/dex.yaml | cut -d' ' -f1)
COMPOSE := $(COMPOSE_PORTS) DEX_CONFIG_SUM=$(DEX_CONFIG_SUM) docker compose -f deploy/compose/docker-compose.yaml
# scripts/compose-wait.sh polls /readyz, because --wait cannot: the app image is distroless and so
# carries no healthcheck. The script's own header says the rest.
COMPOSE_WAIT := $(COMPOSE_PORTS) ./scripts/compose-wait.sh
# Which app service compose-wait polls when it is called on its own. The dex profile's is dropshelf-dex.
COMPOSE_APP_SERVICE ?= dropshelf

# The browser suite in test/e2e. It drives the dex profile of the Compose stack, so its base URL has
# to be the one that stack publishes: E2E_BASE_URL is derived from DROPSHELF_HOST_PORT here, so one
# override moves the stack and the suite together.
E2E_DIR      := test/e2e
E2E_BASE_URL ?= http://drop.localhost:$(DROPSHELF_HOST_PORT)
# WebKit is opt-in in playwright.config.ts (spec 16: on older macOS the *.localhost site names need a
# hosts entry), so one variable decides both what is installed and what runs.
E2E_BROWSERS := chromium firefox$(if $(filter 1,$(E2E_WEBKIT)), webkit,)
# One browser instead of all of them: make e2e-deps e2e E2E_PROJECT=chromium installs and runs only
# that Playwright project. Pull requests run Chromium; the nightly runs Firefox.
E2E_PROJECT ?=
E2E_INSTALL := $(if $(E2E_PROJECT),$(E2E_PROJECT),$(E2E_BROWSERS))
# playwright install --with-deps installs system packages with the Linux package manager. That is
# what the CI job needs and not what a macOS laptop wants, so the flag follows the host rather than
# the caller having to remember which machine they are on.
E2E_WITH_DEPS := $(if $(filter Linux,$(shell uname -s)),--with-deps,)

# The k6 acceptance gate in test/load. k6 runs in its own container, spec 15's own arrangement, so
# nobody has to install it, and the two scripts reach the stack on the published host ports.
#
# K6_HOST_MODE decides how the container gets to those ports: on Linux the host's network namespace
# is the container's, so they are on its own loopback, and on Docker Desktop for Mac or Windows the
# host is a separate machine reached through host-gateway. Either way the two names the login chain
# follows have to be in the container's hosts file, because *.localhost is a rule browsers apply and
# neither glibc nor musl implements it: the control plane, and Dex's issuer host, which the redirect
# chain leaves the control plane for.
#
# The site hosts are not mapped and cannot be. Their names are built from a timestamp inside the
# run, so no entry made when the container starts could name them, which is why the scripts dial the
# control plane's address and put the site's own name in the Host header instead, exactly as
# scripts/smoke.sh does with curl --resolve.
K6_IMAGE     ?= grafana/k6:latest
# The default follows the machine: anything that is not Linux runs Docker in a virtual machine, where
# the host's network namespace is not the container's.
K6_HOST_MODE ?= $(if $(filter Linux,$(shell uname -s)),linux,desktop)
# Which cached-hit limits serve.js holds the stack to: spec (spec 15's own, the default) or runner
# (the nightly's, sized for GitHub's two-CPU runner). test/load/serve.js says why there are two.
LOAD_PROFILE ?= spec
K6_BASE_URL    ?= http://drop.localhost:$(DROPSHELF_HOST_PORT)
K6_METRICS_URL ?= http://drop.localhost:$(DROPSHELF_METRICS_HOST_PORT)/metrics
ifeq ($(K6_HOST_MODE),linux)
K6_NET := --network host --add-host drop.localhost:127.0.0.1 --add-host auth.drop.localhost:127.0.0.1
else
K6_NET := --add-host drop.localhost:host-gateway --add-host auth.drop.localhost:host-gateway
endif
K6 := docker run --rm -i $(K6_NET) -e BASE_URL=$(K6_BASE_URL) -e METRICS_URL=$(K6_METRICS_URL) -e LOAD_PROFILE=$(LOAD_PROFILE) \
        -v $(CURDIR)/test/load:/scripts -w /scripts $(K6_IMAGE)

.PHONY: build build-server build-cli cli-dist release-key release-changes release-notes test test-unit test-gcs test-azure integration-clouds integration-snowflake test-integration lint lint-install lint-version fmt tidy-check vulncheck run demo smoke openapi openapi-check mcp mcp-check docs-check chart-docs chart-docs-check config-docs config-docs-check cli-docs cli-docs-check client-types client-types-check chart-lint chart-install \
        chart-package chart-push chart-verify \
        image image-push image-save image-load \
        web web-deps web-test web-lint web-api-types web-api-types-check dev \
        compose-up compose-dex compose-recreate compose-backends compose-down compose-wait compose-logs \
        integration-local integration-strict e2e e2e-deps load load-image load-data-up load-data load-data-down pins-test

build: build-server build-cli

build-server:
	CGO_ENABLED=0 $(GO) build -ldflags "$(LDFLAGS)" -o bin/dropshelf-server ./cmd/dropshelf-server

build-cli:
	CGO_ENABLED=0 $(GO) build -ldflags "$(LDFLAGS)" -o bin/dropshelf ./cmd/dropshelf

# The CLI as a release ships it, for every platform below: stripped, with paths trimmed, stamped with
# VERSION and COMMIT like the image. Each archive holds the binary and the licence in a folder named
# dropshelf_<version>_<os>_<arch>, a zip for Windows and a tar.gz elsewhere. RELEASES lists every
# released version among the tags, which dropshelf upgrade reads to find the newest patch of the
# instance's line, and SHA256SUMS lists them all. Each archive is put together under dist/cli/.stage,
# the one folder the recipe removes. The
# release workflow attaches dist/cli/ to the tag's release; a person can run it by hand too.
CLI_PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64
cli-dist:
	rm -rf dist/cli
	mkdir -p dist/cli
	@set -e; for p in $(CLI_PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ "$$os" = windows ] && ext=.exe; \
		name=dropshelf_$(VERSION)_$${os}_$${arch}; \
		mkdir -p dist/cli/.stage/$$name; \
		echo "building $$name"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch $(GO) build -trimpath -ldflags "-s -w $(LDFLAGS)" -o dist/cli/.stage/$$name/dropshelf$$ext ./cmd/dropshelf; \
		cp LICENSE dist/cli/.stage/$$name/; \
		if [ "$$os" = windows ]; then (cd dist/cli/.stage && zip -qr ../$$name.zip $$name); \
		else tar -C dist/cli/.stage -czf dist/cli/$$name.tar.gz $$name; fi; \
	done
	rm -rf dist/cli/.stage
	# RELEASES opens with a comment line, which release.ParseIndex skips, so the file is never empty: a
	# pre-release before the first release lists no version, and GitHub refuses an empty asset.
	{ echo "# Every released version of dropshelf, oldest first. dropshelf upgrade reads this list."; \
		git tag --list 'v*' 2> /dev/null | $(GO) run ./internal/release/releasesign -index "$(VERSION)"; } > dist/cli/RELEASES
	cd dist/cli && shasum -a 256 dropshelf_* RELEASES > SHA256SUMS && cat SHA256SUMS
	@if [ -n "$$DROPSHELF_RELEASE_SIGNING_KEY" ]; then \
		$(GO) run ./internal/release/releasesign -sign dist/cli/SHA256SUMS && echo "signed: dist/cli/SHA256SUMS.sig"; \
	else echo "DROPSHELF_RELEASE_SIGNING_KEY is unset, so SHA256SUMS is not signed and dropshelf upgrade would refuse it"; fi

# Makes a release signing key pair and prints it (internal/release says how the keys are used). Run
# it twice, for the signing key and a spare kept offline; both public keys go into
# release.TrustedKeys, and the signing key's private half into the repository secret
# DROPSHELF_RELEASE_SIGNING_KEY. Nothing is written to disk.
release-key:
	@$(GO) run ./internal/release/releasesign -generate

# The Compose stack's Postgres, which every store-backed test runs on, each on a schema of its own
# (internal/lifecycletest). It is defaulted here so a laptop with the stack up needs nothing else;
# without the stack the first such test fails and names make compose-backends. An operator with a
# Postgres of their own sets DROPSHELF_TEST_POSTGRES_URL in the environment, which wins.
TEST_POSTGRES_URL := postgres://dropshelf:dropshelf@127.0.0.1:5432/dropshelf?sslmode=disable

# make test uses Go's test cache, here and in CI: a package whose code and inputs are unchanged since its
# last passing run is reported as cached rather than run again, so a run after a small change reruns only
# what it touched and leaves the database and the laptop mostly alone. go clean -testcache forces a full
# run. The race detector stays on: the server is concurrent throughout (caches, singleflight, streams,
# the deploy workers), and a data race is a bug no other check catches.
test:
	DROPSHELF_TEST_POSTGRES_URL="$${DROPSHELF_TEST_POSTGRES_URL:-$(TEST_POSTGRES_URL)}" $(GO) test ./... -race

# make test without the integration and lifecycle packages, which integration-strict runs with every
# backend configured. CI runs the two together, so each of those packages runs once there rather than
# once here with the S3 suite skipping and again in integration-strict. A recursive variable, so the
# go list only runs when this target does.
UNIT_PKGS = $(filter-out $(shell $(GO) list $(INTEGRATION_PKGS) $(LIFECYCLE_PKGS)),$(shell $(GO) list ./...))
test-unit:
	DROPSHELF_TEST_POSTGRES_URL="$${DROPSHELF_TEST_POSTGRES_URL:-$(TEST_POSTGRES_URL)}" $(GO) test $(UNIT_PKGS) -race

# Runs the driver conformance suites and the lifecycle interleaving tests against real backends. The
# S3 suite skips without the DROPSHELF_TEST_S3_* variables (see internal/blob/s3); the Postgres
# suite and the interleaving tests fail without DROPSHELF_TEST_POSTGRES_URL, the way every
# store-backed test does since internal/lifecycletest stopped skipping.
#
# The package list is a variable because integration-strict below runs the same packages, and two
# lists that could disagree would make the strict variant check a suite the plain one does not.
INTEGRATION_PKGS := ./internal/store/postgres/ ./internal/blob/s3/ ./internal/connector/ ./internal/connector/postgres/ ./internal/storagecheck/

# The packages holding the lifecycle interleaving tests, which live beside the code each finding is
# in rather than in a suite of their own. They are a second variable because they are a different
# kind of check from the conformance suites, and they are run by both targets below because a suite
# CI does not run is a suite that rots.
#
# internal/deploy also holds one interleaving test that needs no backend, so that one runs under make
# test as well. internal/admin is here for its last-enabled-admin interleaving test.
LIFECYCLE_PKGS := ./internal/deploy/ ./internal/reaper/ ./internal/admin/

test-integration:
	$(GO) test $(INTEGRATION_PKGS) $(LIFECYCLE_PKGS) -count=1 -v

# The linters and formatters .golangci.yml enables, then the go.mod tidy check. CI runs the same
# linter version through golangci-lint-action, which reads GOLANGCI_LINT_VERSION from this file.
lint: lint-install tidy-check
	$(GOLANGCI_LINT) run ./...

# Rewrites every file the formatters in .golangci.yml would report: gofmt, and goimports' grouping.
fmt: lint-install
	$(GOLANGCI_LINT) fmt ./...

# Installs the pinned linter when it is missing or the wrong version, so lint and fmt behave the same
# on a fresh laptop. Skipped entirely when GOLANGCI_LINT was overridden (see above).
lint-install:
	@if [ "$(GOLANGCI_LINT_INSTALL)" = yes ]; then \
		$(GOLANGCI_LINT) --version 2>/dev/null | grep -qF " $(patsubst v%,%,$(GOLANGCI_LINT_VERSION)) " || \
			$(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION); \
	fi

# Fails when go mod tidy would change go.mod or go.sum: a dependency imported but not required, or
# required and no longer imported. go mod tidy fixes it.
tidy-check:
	$(GO) mod tidy -diff

# Prints the pinned linter version, for CI's golangci-lint-action.
lint-version:
	@echo $(GOLANGCI_LINT_VERSION)

# Reports known vulnerabilities in this module's dependencies and in the standard library of the
# toolchain that runs it. Source mode, so a finding means the vulnerable symbol is actually reachable
# from this code. It needs the network: the vulnerability database lives at vuln.go.dev.
#
# The standard library half is worth knowing about before it surprises you. Findings here follow the
# toolchain you are on, not this repository: a machine one patch behind gets a page of standard
# library CVEs and no finding about this code at all. That is not a false positive, it is a reason to
# update Go.
#
# Which toolchain that is, here and in CI, is go.mod's toolchain directive: go1.26.12, the same one
# the Dockerfile builds the shipped binary with. So this target scans what ships. A standard-library
# finding is then a real one, and the fix is to raise that directive and the Dockerfile's base image
# together; internal/toolchaincheck fails make test if only one of them moves. Overriding the
# selection (GOTOOLCHAIN=local, say) scans your own toolchain instead and answers a different
# question from the one CI asks.
vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

# Regenerates the checked-in document from the route table. A test fails when the two disagree.
openapi:
	$(GO) run ./internal/api/openapigen > api/openapi.yaml
	@echo "api/openapi.yaml regenerated; run make web-api-types and make client-types to carry it into the dashboard's and the CLI's types."

# The drift gate: regenerate, then fail if the checked-in copy moved. A test already fails when the
# document and the route table disagree, so this catches the other half, a generator change nobody
# committed the output of. The diff itself is the error message.
openapi-check: openapi
	git diff --exit-code -- api/openapi.yaml

# The MCP server's tools and resources as data, for the documentation site. mcpgen describes the
# server with every feature switched on, so every tool is listed.
mcp:
	$(GO) run ./internal/mcpserver/mcpgen > api/mcp.json

# The drift gate for api/mcp.json, like openapi-check: regenerate, then fail if the copy moved.
mcp-check: mcp
	git diff --exit-code -- api/mcp.json

# The CLI client's API types, generated from api/openapi.yaml, so a response the server changes is a
# compile error in the CLI rather than a field it quietly stops reading. Problem is left out: the
# client's own error type carries the problem's extension members. Run it after make openapi.
client-types:
	$(GO) run ./internal/client/clientgen -skip Problem api/openapi.yaml > internal/client/types.gen.go

# The drift gate for the file above, the CLI's half of openapi-check, as web-api-types-check is the
# dashboard's.
client-types-check: client-types
	git diff --exit-code -- internal/client/types.gen.go

# helm lint is the chart's syntax and schema check. The values it renders with are the defaults, so
# a default that does not render fails here. charts/render_test.go then asserts the spec 13.2 values
# in what those defaults render (security context, probes, ports, resources, the two emptyDirs, the
# metrics annotations and the ingress port), as typed fields rather than substrings of the text. It
# is behind the chart build tag because it needs helm, which make test does not.
# --quiet prints warnings and errors only, which drops the one standing INFO line, that Chart.yaml
# has no icon: the project has none to name.
#
# scripts/chart-refusals.sh is the other half: the settings the chart refuses, a floating or empty
# image tag, each value dropshelf.guards names and each ingress-shim annotation, each rendered once,
# and a render that succeeds, or fails with some other message, fails this target. It also checks
# that no PodDisruptionBudget renders on a one-replica floor, where it would block every drain.
# The documentation pages under docs/, which the docs site renders as they are: front matter, and the
# writing rules a search can enforce (no em-dashes, banned words, heading levels).
docs-check:
	./scripts/docs-check.sh

# What changed since the newest release: the commits, then each surface a version promises about
# (docs/versioning.md) with how much of it changed. The first thing to read when cutting a release.
# SINCE names another tag to compare with.
release-changes:
	@./scripts/release-changes.sh $(SINCE)

# One release's notes, the text of its GitHub release, written from its file in docs/changelog/:
# make release-notes VERSION=v0.2.0. It checks every release file first, and fails when the release
# has none, so run it before the tag is made. The release workflow publishes the same text.
release-notes:
	@$(GO) run ./internal/changelog/changelognotes -version "$(VERSION)"

chart-lint:
	helm lint --quiet charts/dropshelf
	$(GO) test -tags chart ./charts/ -count=1
	./scripts/chart-refusals.sh
	@for f in charts/dropshelf/examples/*.yaml; do \
		helm template dropshelf charts/dropshelf -f "$$f" >/dev/null || { echo "chart-lint: $$f does not render" >&2; exit 1; }; \
	done

# The chart's reference for the documentation site, api/chart.json, and the values.schema.json Helm
# validates every install against, both from the "# --" comments in values.yaml (see
# internal/chartdoc). A key without a description fails it and is named.
chart-docs:
	$(GO) run ./internal/chartdoc/chartgen -schema charts/dropshelf/values.schema.json > api/chart.json

# The drift gate for the two files above, like openapi-check.
chart-docs-check: chart-docs
	git diff --exit-code -- api/chart.json charts/dropshelf/values.schema.json

# The configuration reference for the documentation site: every key with its environment variable,
# type, default and description, read from the Config struct, Default(), Validate, Redacted and each
# field's doc comment. A key without a doc comment fails it and is named.
config-docs:
	$(GO) run ./internal/config/configgen > api/config.json

config-docs-check: config-docs
	git diff --exit-code -- api/config.json

# The CLI reference for the documentation site: every command, subcommand and flag, from the CLI's own
# command table and flag sets, as the completion scripts read them.
cli-docs:
	$(GO) run ./internal/cli/cligen > api/cli.json

cli-docs-check: cli-docs
	git diff --exit-code -- api/cli.json

# The kind cluster make chart-install installs into. CI's helm/kind-action creates it under this
# name; kind create cluster --name dropshelf is the same cluster on a laptop.
KIND_CLUSTER ?= dropshelf

# chart-install installs the chart for real, once per charts/dropshelf/ci/*-values.yaml file, runs
# helm test against each release and uninstalls it. ct install creates a namespace per install and
# deletes it afterwards, so no release is left on the cluster. The Postgres fixture below is the one
# thing that stays, in the namespace its own file names, and applying it again changes nothing.
#
# It needs a kind cluster named $(KIND_CLUSTER) as kubectl's current context, and the image make image
# IMAGE=ghcr.io/dropshelf/dropshelf VERSION=ci builds. The kind values ask for the tag ci with
# pullPolicy Never, so the image is loaded onto the cluster's nodes here and is never pulled, and
# IMAGE has to stay the chart's image.repository, which is this file's default. ct lint first, because
# it checks what helm lint does not: Chart.yaml against chart-testing's schema, and the chart's YAML
# files against its yamllint rules.
#
# Those two are files, chart_schema.yaml and lintconf.yaml, that ct reads from ., ~/.ct or /etc/ct,
# and it runs yamllint and yamale beside them. CI's helm/chart-testing-action installs all four,
# the files under /etc/ct. A laptop copies the two files from the etc directory of the
# chart-testing release archive into ~/.ct, or points CT_CHART_YAML_SCHEMA and CT_LINT_CONF at
# them, and installs yamllint and yamale with pip; without them ct lint stops before ct install
# runs. The laptop check that needs none of this is make chart-lint.
#
# The Postgres fixture in charts/dropshelf/ci/postgres.yaml is applied and waited for first, so the
# migration Job, which has one retry, meets a database that answers.
chart-install:
	kind load docker-image $(IMAGE):ci --name $(KIND_CLUSTER)
	kubectl apply -f charts/dropshelf/ci/postgres.yaml
	kubectl -n dropshelf-ci-postgres rollout status deployment/postgres --timeout=120s
	ct lint --config charts/dropshelf/ci/ct.yaml --all
	ct install --config charts/dropshelf/ci/ct.yaml --all

# chart-package packages the chart with the git tag as both versions, the chart's without the v, so
# a chart version and an image version are one git tag: 0.1.0 names v0.1.0. It packages a staged
# copy under $(CHART_DIST)/chart-stage whose image.repository is $(IMAGE), because the chart has to
# name the image the release pushed, and the release pushes under its own owner; the checkout's
# values.yaml keeps its default. The staged line is read back before packaging, so a values.yaml
# whose repository line moved fails here rather than publishing a chart that names the default.
#
# chart-push pushes that package to the OCI registry beside the image. Only the release workflow
# runs it: VERSION defaults to git describe, which is not a semver on an untagged checkout, and
# helm package refuses it, which is the right answer for a checkout nobody released. chart-package
# alone pushes nothing, so a person can inspect what a release would publish with, for example,
# make chart-package VERSION=v0.0.1 IMAGE=ghcr.io/someone/dropshelf CHART_DIST=/tmp/chart.
CHART_DIST     ?= bin
CHART_REGISTRY ?= oci://ghcr.io/dropshelf/charts
CHART_VERSION   = $(patsubst v%,%,$(VERSION))
chart-package:
	rm -rf $(CHART_DIST)/chart-stage
	mkdir -p $(CHART_DIST)/chart-stage
	cp -R charts/dropshelf $(CHART_DIST)/chart-stage/
	sed 's|^  repository: .*$$|  repository: $(IMAGE)|' charts/dropshelf/values.yaml \
	  > $(CHART_DIST)/chart-stage/dropshelf/values.yaml
	@test "$$(grep -c '^  repository: ' $(CHART_DIST)/chart-stage/dropshelf/values.yaml)" = 1 && \
	  grep -qxF '  repository: $(IMAGE)' $(CHART_DIST)/chart-stage/dropshelf/values.yaml || { \
	    echo "chart-package: the staged values.yaml does not name exactly one image.repository, $(IMAGE)" >&2; \
	    exit 1; }
	helm package $(CHART_DIST)/chart-stage/dropshelf --version $(CHART_VERSION) --app-version $(VERSION) \
	  --destination $(CHART_DIST)

chart-push: chart-package
	helm push $(CHART_DIST)/dropshelf-$(CHART_VERSION).tgz $(CHART_REGISTRY)

# chart-verify reads a chart back and fails unless it is the one chart-package makes for this VERSION
# and IMAGE: its version is the tag without the v, its appVersion is the tag, which is the image tag
# it defaults to, and its image.repository is IMAGE. The release runs it against the registry after
# chart-push, so the published artefact is checked rather than the push trusted. CHART_REF defaults to
# that published chart and can name a local package instead, which is how the checks are run without
# a registry: make chart-verify VERSION=v0.0.1 IMAGE=ghcr.io/someone/dropshelf
# CHART_REF=/tmp/chart/dropshelf-0.0.1.tgz CHART_DIST=/tmp/chart. helm ignores --version for a local
# package, which is why the version line is checked as well. The matches are whole-line and literal,
# so the dots in a version are not wildcards.
CHART_REF ?= $(CHART_REGISTRY)/dropshelf
chart-verify:
	mkdir -p $(CHART_DIST)
	helm show chart $(CHART_REF) --version $(CHART_VERSION) > $(CHART_DIST)/verify-chart.yaml
	helm show values $(CHART_REF) --version $(CHART_VERSION) > $(CHART_DIST)/verify-values.yaml
	@cat $(CHART_DIST)/verify-chart.yaml
	@grep -qxF 'version: $(CHART_VERSION)' $(CHART_DIST)/verify-chart.yaml || { \
	  echo "chart-verify FAILED: $(CHART_REF) has no version $(CHART_VERSION)" >&2; exit 1; }
	@grep -qxF 'appVersion: $(VERSION)' $(CHART_DIST)/verify-chart.yaml || { \
	  echo "chart-verify FAILED: the appVersion of $(CHART_REF) is not $(VERSION)" >&2; exit 1; }
	@grep -qxF '  repository: $(IMAGE)' $(CHART_DIST)/verify-values.yaml || { \
	  echo "chart-verify FAILED: the image.repository of $(CHART_REF) is not $(IMAGE)" >&2; exit 1; }
	@echo "chart-verify OK: $(CHART_REF) $(CHART_VERSION) names $(IMAGE):$(VERSION)"

# run and dev start the server on deploy/dev/config.yaml, whose database is the Compose stack's
# Postgres: make compose-backends first. smoke does the same on a schema of its own.
run: build
	./bin/dropshelf-server serve --config deploy/dev/config.yaml

# demo installs the demo sites into the make run loop's instance, once. A stack that has them is a
# no-op; dropshelf-server demo install --again adds a demo an admin removed.
demo: build
	./bin/dropshelf-server demo install --config deploy/dev/config.yaml

smoke: build
	./scripts/smoke.sh

# image builds for the local platform and loads the result into the daemon, for compose and for
# manual runs. --load takes one platform, which is why this target names none: image-push is the
# multi-architecture build.
# CI supplies persistent layer caching; local builds retain buildx's local cache by default.
IMAGE_CACHE_FROM ?=
IMAGE_CACHE_TO ?=
image:
	docker buildx build --load -t $(IMAGE):$(VERSION) -t $(IMAGE):dev \
	  $(if $(IMAGE_CACHE_FROM),--cache-from $(IMAGE_CACHE_FROM)) \
	  $(if $(IMAGE_CACHE_TO),--cache-to $(IMAGE_CACHE_TO)) \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) .

# image-save writes the image make image built to a file, under the name the Compose file runs, and
# image-load reads it back. CI builds the image once, in its image job, and the browser suite's job
# and the chart install load that file instead of building the same image again. IMAGE_LOAD_TAG
# adds a tag after loading: the chart install's kind values ask for $(IMAGE):ci.
COMPOSE_IMAGE := ghcr.io/dropshelf/dropshelf:dev
IMAGE_TAR     ?= dropshelf-image.tar
image-save:
	docker tag $(IMAGE):dev $(COMPOSE_IMAGE)
	docker save -o $(IMAGE_TAR) $(COMPOSE_IMAGE)

image-load:
	docker load -i $(IMAGE_TAR)
	$(if $(IMAGE_LOAD_TAG),docker tag $(COMPOSE_IMAGE) $(IMAGE):$(IMAGE_LOAD_TAG))

# image-push builds both architectures and pushes; the release workflow calls this. Every caller has
# to pass VERSION and COMMIT, this target and the release workflow alike: .dockerignore excludes .git,
# so a build that omits them produces an image whose "dropshelf-server version" reports dev and none.
#
# IMAGE_EXTRA_TAGS is what the release adds latest with: spec 13.1 has latest track the newest
# release, and naming both tags on one build is what keeps them the same digest rather than two
# builds of the same commit. Whether to name it is the workflow's decision and not this target's,
# because a pre-release tag must publish its own name alone; release.yml says why. It is empty by
# default, so a manual push publishes the version tag alone and cannot move latest by accident.
IMAGE_EXTRA_TAGS ?=
image-push:
	docker buildx build --platform linux/amd64,linux/arm64 --push -t $(IMAGE):$(VERSION) \
	  $(foreach tag,$(IMAGE_EXTRA_TAGS),-t $(IMAGE):$(tag)) \
	  --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) .

# Brings the default stack up: MinIO, its bucket bootstrap, Postgres and one dropshelf container with
# auth.provider none, at http://drop.localhost:8080. Depends on image so the stack always runs the
# current tree. --wait covers the services that have healthchecks, and compose-wait covers the app,
# which cannot have one.
compose-up: image
	$(COMPOSE) up -d --wait
	$(COMPOSE_WAIT) dropshelf
	$(COMPOSE) run --rm --no-deps dropshelf demo install

# The same stack with OIDC through Dex. A profile on the command line replaces the .env value rather
# than adding to it, which is what keeps both app services from wanting the same port.
#
# COMPOSE_DEX_IMAGE is the target that provides the image first. It is make image, so the stack runs
# the current tree; CI's browser job sets it empty after make image-load has loaded the image its
# image job built.
COMPOSE_DEX_IMAGE ?= image
compose-dex: $(COMPOSE_DEX_IMAGE)
	COMPOSE_PROFILES=dex $(COMPOSE) up -d --wait
	COMPOSE_PROFILES=dex $(COMPOSE_WAIT) dropshelf-dex
	COMPOSE_PROFILES=dex $(COMPOSE) run --rm --no-deps dropshelf-dex demo install

# Recreates the app container and nothing else. This is the recovery for the tmpfs restart trap the
# runbook's section 6 describes: Docker remounts the spool tmpfs mode 755 on start where it was 1777
# on create, so a stopped and started stack comes back refusing every deploy, and only a create
# re-establishes the mode. --force-recreate is what makes a create happen for a container whose
# configuration has not changed, which a plain up would leave alone, and --no-deps leaves Postgres,
# MinIO and Dex exactly as they are. No volume is named and none is removed, so the database and the
# bucket survive: that is the difference from compose-down, which is the destructive target.
#
# Set COMPOSE_PROFILES=dex and COMPOSE_APP_SERVICE=dropshelf-dex for the dex stack, the same pair
# compose-wait takes. Both reach the recipe from the environment, so the profile Compose selects and
# the service named here cannot disagree. No image dependency, deliberately: this recovers a running
# stack rather than rolling out a new build.
compose-recreate:
	$(COMPOSE) up -d --force-recreate --no-deps $(COMPOSE_APP_SERVICE)
	$(COMPOSE_WAIT) $(COMPOSE_APP_SERVICE)

# Just the backends the driver conformance suites need, from the same compose file the development
# stack uses, so CI and a laptop test against one definition of Postgres and MinIO rather than two.
# No app service is named, so this starts no dropshelf container and builds no image.
#
# minio-init is a run and not part of --wait because --wait fails on a service it was asked to start
# that then exits, exit code 0 included: it tolerates that only for a service some other service
# waits on with service_completed_successfully, which is how make compose-up gets away with it. run
# gives the same one-shot with its exit code as this target's, so a bucket that could not be created
# fails here rather than as a confusing S3 failure later.
compose-backends:
	$(COMPOSE) up -d --wait minio postgres
	$(COMPOSE) run --rm minio-init

# The blob emulators for the GCS and Azure conformance suites. A file of their own, so the app stacks,
# the dex one included, stay exactly as they are (design 2026-10-04 section 13.3).
BLOBTEST := docker compose -f deploy/compose/blobtest.yaml

# wait-http polls a URL until an HTTP answer comes back, any status, for at most 30 seconds. The
# emulators have no healthcheck, so up -d returns as soon as the container starts, and a port Docker
# has published accepts a connection before the emulator behind it listens: only a real HTTP status
# says it is serving.
wait-http = for i in $$(seq 60); do [ "$$(curl -s -o /dev/null -w '%{http_code}' $(1))" != 000 ] && exit 0; sleep 0.5; done; echo "nothing answered at $(1)" >&2; exit 1

test-gcs:
	$(BLOBTEST) up -d fake-gcs
	@$(call wait-http,http://127.0.0.1:4443/storage/v1/b)
	DROPSHELF_TEST_GCS_ENDPOINT=http://127.0.0.1:4443 DROPSHELF_TEST_GCS_BUCKET=dropshelf-test \
		$(GO) test ./internal/blob/gcs/ -count=1 -v

# Azurite's well-known development account; it is public and grants nothing outside the emulator.
AZURITE_CONN := DefaultEndpointsProtocol=http;AccountName=devstoreaccount1;AccountKey=Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==;BlobEndpoint=http://127.0.0.1:10000/devstoreaccount1;

test-azure:
	$(BLOBTEST) up -d azurite
	@$(call wait-http,http://127.0.0.1:10000/devstoreaccount1)
	DROPSHELF_TEST_AZURE_CONNECTION_STRING='$(AZURITE_CONN)' DROPSHELF_TEST_AZURE_CONTAINER=dropshelf-test \
		$(GO) test ./internal/blob/azure/ -count=1 -v

# Both profiles, so one target tears down whichever stack is up, volumes included.
#
# This target deletes data: -v removes the Postgres and MinIO volumes, so every site, every user row
# and every stored object goes with it. The name says down and the command is down -v, which is a
# trap worth naming here. It keeps the name anyway, for two reasons. CI depends on the wipe, since a
# self-hosted runner that kept the volumes would carry one job's rows into the next job's
# conformance suites, and the quickstart page plus three CI steps already call it by this name,
# twice in ci.yml and once in nightly.yml. What is not acceptable is a reader reaching for it as a restart:
# compose-recreate above is the non-destructive one, and it is what the runbook prescribes.
compose-down:
	COMPOSE_PROFILES=none,dex $(COMPOSE) down -v

# Every container's log, whichever profile is up, on stdout. CI redirects this into a file it
# attaches to a failed run; a person can read it directly. Both profiles are named for the reason
# compose-down names both.
compose-logs:
	@COMPOSE_PROFILES=none,dex $(COMPOSE) logs --no-color

# Waits for an already running stack, for a caller that did not start it itself. Set
# COMPOSE_APP_SERVICE=dropshelf-dex and COMPOSE_PROFILES=dex for the dex profile.
compose-wait:
	$(COMPOSE_WAIT) $(COMPOSE_APP_SERVICE)

# The environment that points Plan 2's driver suites at the compose stack, on the published ports
# rather than the compose network. The bucket is dropshelf-test, which minio-init creates alongside
# the one the stack serves from, so a conformance run never touches deployed sites. One definition,
# used by both targets below, because a CI run and a local run reaching different backends would
# make each other's results meaningless.
INTEGRATION_ENV := \
	DROPSHELF_TEST_POSTGRES_URL='$(TEST_POSTGRES_URL)' \
	DROPSHELF_TEST_S3_ENDPOINT=http://127.0.0.1:9000 DROPSHELF_TEST_S3_BUCKET=dropshelf-test \
	AWS_ACCESS_KEY_ID=dropshelf AWS_SECRET_ACCESS_KEY=dropshelf-secret AWS_REGION=us-east-1

# integration-local runs those suites against a stack a developer already has up.
integration-local:
	$(INTEGRATION_ENV) $(MAKE) test-integration

# integration-strict is what CI runs, and it distrusts a green result. The S3 suite skips when its
# backend variables are unset, and a skipped test is a passing test, so a job whose MinIO never
# arrived, or whose bucket was never created, would report success having checked nothing. So the
# log is read back: no test may have skipped, and the three conformance suites, the Postgres store's,
# the S3 driver's and the Postgres connector driver's, must have passed by name. TestConformance is
# the entry point of each, once per package, which is why three is the number.
#
# The status goes through a file because the run is piped into tee, so a person watching CI sees the
# output as it happens rather than after; pipefail would do instead, and is not in POSIX sh.
integration-strict:
	@log=$$(mktemp) status=$$(mktemp); \
	trap 'rm -f "$$log" "$$status"' EXIT INT TERM; \
	{ $(INTEGRATION_ENV) $(GO) test $(INTEGRATION_PKGS) $(LIFECYCLE_PKGS) -race -count=1 -v; echo $$? >"$$status"; } | tee "$$log"; \
	if [ "$$(cat "$$status")" != 0 ]; then exit 1; fi; \
	skipped=$$(grep -c -- '--- SKIP' "$$log" || true); \
	if [ "$$skipped" != 0 ]; then \
		echo "integration FAILED: $$skipped tests skipped, so a backend was not configured or not reachable" >&2; \
		exit 1; \
	fi; \
	ran=$$(grep -c '^--- PASS: TestConformance ' "$$log" || true); \
	if [ "$$ran" != 3 ]; then \
		echo "integration FAILED: expected the Postgres store, S3 and Postgres connector conformance suites to pass, saw $$ran" >&2; \
		exit 1; \
	fi; \
	echo "integration OK: the Postgres store, S3 and Postgres connector conformance suites ran, and nothing skipped"

# integration-clouds is integration-strict's counterpart for the GCS and Azure drivers (design
# 2026-10-04 section 13.3). Both suites skip without their emulator, and a skipped suite is a passing
# one, so the log is read back: no skip at all, and both TestConformance entries passed by name. The
# emulators come from their own Compose file, so the app stacks are untouched.
integration-clouds:
	@$(BLOBTEST) up -d fake-gcs azurite
	@$(call wait-http,http://127.0.0.1:4443/storage/v1/b)
	@$(call wait-http,http://127.0.0.1:10000/devstoreaccount1)
	@log=$$(mktemp) status=$$(mktemp); \
	trap 'rm -f "$$log" "$$status"' EXIT INT TERM; \
	{ DROPSHELF_TEST_GCS_ENDPOINT=http://127.0.0.1:4443 DROPSHELF_TEST_GCS_BUCKET=dropshelf-test \
	  DROPSHELF_TEST_AZURE_CONNECTION_STRING='$(AZURITE_CONN)' DROPSHELF_TEST_AZURE_CONTAINER=dropshelf-test \
	  $(GO) test ./internal/blob/gcs/ ./internal/blob/azure/ -race -count=1 -v; echo $$? >"$$status"; } | tee "$$log"; \
	if [ "$$(cat "$$status")" != 0 ]; then exit 1; fi; \
	if grep -q -- '--- SKIP' "$$log"; then echo "integration-clouds FAILED: a suite skipped, so an emulator was not reachable" >&2; exit 1; fi; \
	ran=$$(grep -c '^--- PASS: TestConformance ' "$$log" || true); \
	if [ "$$ran" != 2 ]; then echo "integration-clouds FAILED: expected the GCS and Azure conformance suites to pass, saw $$ran" >&2; exit 1; fi; \
	echo "integration-clouds OK: the GCS and Azure conformance suites both ran"

# integration-snowflake runs the connector conformance suite against a real Snowflake account
# (connectors design 2026-10-26 section 17). It needs DROPSHELF_TEST_SNOWFLAKE_ACCOUNT, _USER, _ROLE,
# _WAREHOUSE, _DATABASE and _PRIVATE_KEY (a PEM or a path to one), and _SETUP_ROLE to create the
# fixture; the suite skips without them, and a skip fails this target as it does integration-clouds.
integration-snowflake:
	@log=$$(mktemp) status=$$(mktemp); \
	trap 'rm -f "$$log" "$$status"' EXIT INT TERM; \
	{ $(GO) test ./internal/connector/snowflake/ -run TestConformance -race -count=1 -v; echo $$? >"$$status"; } | tee "$$log"; \
	if [ "$$(cat "$$status")" != 0 ]; then exit 1; fi; \
	if grep -q -- '--- SKIP: TestConformance' "$$log"; then echo "integration-snowflake FAILED: the suite skipped, so an DROPSHELF_TEST_SNOWFLAKE_ variable is missing" >&2; exit 1; fi; \
	echo "integration-snowflake OK: the Snowflake conformance suite ran"

# Installs the browser suite's dependencies from its lockfile, and the browsers themselves.
e2e-deps:
	cd $(E2E_DIR) && npm ci && npx playwright install $(E2E_WITH_DEPS) $(E2E_INSTALL)

# Runs the browser suite against a stack that is already up, on the local host ports; it is not run
# from make test, which needs only the Compose Postgres.
#
# The profile is checked rather than assumed. Every sign-in case needs real OIDC and the default
# stack is auth.provider none, where there is no sign-in screen at all, and the two profiles publish
# the same host port, so a readiness probe cannot tell them apart: with the wrong stack up the wait
# would pass and every assertion about signing in would fail for a reason that is nowhere on screen.
#
# Then the wait, which is Task 12's own polling rather than a second waiting mechanism. docker
# compose up --wait returns as soon as the app's process exists, because the image is distroless and
# carries no healthcheck, so a suite that started on that would meet a server still running
# migrations. A caller who came through make compose-dex has already waited, and this returns at once.
# The server is already running in Compose. Only the CLI browser scenarios need a local binary.
e2e: build-cli
	@$(COMPOSE) ps --services --status running | grep -qx dropshelf-dex || { \
		echo 'make e2e needs the dex stack: run make compose-dex first, with the same DROPSHELF_HOST_PORT.' >&2; \
		exit 1; \
	}
	COMPOSE_PROFILES=dex $(COMPOSE_WAIT) dropshelf-dex
	cd $(E2E_DIR) && E2E_BASE_URL=$(E2E_BASE_URL) E2E_WEBKIT=$(E2E_WEBKIT) npm test$(if $(E2E_PROJECT), -- --project=$(E2E_PROJECT))

# The 50 MB fixture the deploy scenario uploads. It is generated rather than committed, and the
# generator borrows fflate from the browser suite's dependencies, so make e2e-deps has to have run.
test/load/fixture-50mb.zip:
	node test/load/gen-fixture.mjs

# load is spec 15's acceptance gate, and it fails on any threshold the specification states. It runs
# against a stack that is already up, like make e2e, and it is not part of make test, which needs
# only the Compose Postgres.
#
# The dex profile is checked rather than assumed, for the reason make e2e gives, and one more of its
# own: spec 15 measures with a visitor cookie on the path, so the auth branch is part of what is
# being measured, and the default stack is auth.provider none, where there is no login to perform at
# all. Then Task 12's wait, so a run cannot start against a server still opening its database; a
# caller who came through make compose-dex has already waited and this returns at once.
load: test/load/fixture-50mb.zip
	@$(COMPOSE) ps --services --status running | grep -qx dropshelf-dex || { \
		echo 'make load needs the dex stack: run make compose-dex first, with the same DROPSHELF_HOST_PORT.' >&2; \
		exit 1; \
	}
	COMPOSE_PROFILES=dex $(COMPOSE_WAIT) dropshelf-dex
	$(K6) run serve.js
	$(K6) run deploy.js

# The data-path load run (test/load/data.js and test/load/loadkit). Where make load measures static
# serving on whatever dex stack is up, this run measures the paths that reach Postgres, on a stack of
# its own that it can fill with members and drops: deploy/compose/docker-compose.load.yaml, as the
# Compose project dropshelf-load. That file's header says what the stack changes and why. The
# project name and the profile are set in the environment, where they win over deploy/compose/.env,
# so scripts/compose-wait.sh finds this project's container without being told about it.
#
# The host ports are this stack's own, so it can run beside a development stack on the defaults.
# LOAD_PG_DELAY_MS is the latency Toxiproxy adds to each round trip between the app and Postgres;
# load-data-up sets it through the proxy's API every time it runs, so a second run with another
# value needs no restart, and 0 is the same machine with the network taken away again.
LOAD_HOST_PORT      ?= 18080
LOAD_METRICS_PORT   ?= 19090
LOAD_PG_PORT        ?= 15432
LOAD_TOXIPROXY_PORT ?= 18474
LOAD_PG_DELAY_MS    ?= 1
LOAD_IMAGE          := $(IMAGE):load
LOAD_ENV := COMPOSE_PROJECT_NAME=dropshelf-load COMPOSE_PROFILES=dex \
            DROPSHELF_HOST_PORT=$(LOAD_HOST_PORT) DROPSHELF_METRICS_HOST_PORT=$(LOAD_METRICS_PORT) \
            LOAD_PG_PORT=$(LOAD_PG_PORT) LOAD_TOXIPROXY_PORT=$(LOAD_TOXIPROXY_PORT)
LOAD_COMPOSE := $(LOAD_ENV) DEX_CONFIG_SUM=$(DEX_CONFIG_SUM) docker compose \
                -f deploy/compose/docker-compose.yaml -f deploy/compose/docker-compose.load.yaml
LOAD_TOXICS := http://127.0.0.1:$(LOAD_TOXIPROXY_PORT)/proxies/postgres/toxics

# The image this stack runs, under a tag of its own. make image also moves the dev tag, and a
# development stack on this machine runs that tag: building for a load run must not change what the
# next compose-dex starts.
load-image:
	docker buildx build --load -t $(LOAD_IMAGE) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) .

# Starts the stack, waits for the app, then sets the latency. The toxic is removed before it is added
# so the target can be run again: removing one that is not there answers 404, which is not a failure
# here, and the add that follows must succeed.
load-data-up: load-image
	$(LOAD_COMPOSE) up -d --wait
	$(LOAD_ENV) ./scripts/compose-wait.sh dropshelf-dex
	@curl -s -o /dev/null -X DELETE $(LOAD_TOXICS)/pg_delay
	@curl -fsS -o /dev/null -X POST $(LOAD_TOXICS) \
		-d '{"name":"pg_delay","type":"latency","stream":"downstream","attributes":{"latency":$(LOAD_PG_DELAY_MS),"jitter":0}}'
	@echo 'load stack up: app on $(LOAD_HOST_PORT), metrics on $(LOAD_METRICS_PORT), Postgres on $(LOAD_PG_PORT), $(LOAD_PG_DELAY_MS) ms added to each database round trip'

# The run itself: the stack, the seed, then three things at once for LOAD_MINUTES, and a page about
# them. k6 sends the request traffic of test/load/data.js at LOAD_SCALE times its mix, loadkit
# streams holds LOAD_STREAMS change streams open and edits documents under them, and loadkit capture
# records the server and Postgres meanwhile. Everything lands in test/load/results/<LOAD_RUN>/,
# which git ignores, and summary.md there is the page to read. A run asserts nothing about speed.
#
# The seed is made once: a stack that already holds the load members is left as it is, so
# LOAD_MEMBERS and LOAD_DROPS take effect on a fresh stack only, after load-data-down. A run adds
# documents to the data drops, and a drop holds 20,000, so after a dozen long runs the summary's
# count of writes refused by a full drop starts to climb: load-data-down starts over.
#
# k6 leaves with 99 when under 99% of its requests got the status they should, which a server past
# its limit produces and the summary shows, so that is reported and is not a failed run. Any other
# failure of the three is, and so is a run where under half the requests got the right status or no
# stream opened: loadkit summary refuses that one, because it measured a broken setup.
LOAD_SCALE   ?= 1
LOAD_MINUTES ?= 5
LOAD_MEMBERS ?= 1000
LOAD_DROPS   ?= 10000
LOAD_STREAMS ?= 2000
LOAD_RUN     := $(or $(LOAD_RUN),$(shell date +%Y%m%d-%H%M%S))
LOAD_DIR     := test/load/results/$(LOAD_RUN)
LOAD_BASE    := http://drop.localhost:$(LOAD_HOST_PORT)
LOAD_DB      := postgres://dropshelf:dropshelf@127.0.0.1:$(LOAD_PG_PORT)/dropshelf?sslmode=disable
# The container writes k6.json into the run's folder, so it runs as the user who owns that folder.
LOAD_K6 := docker run --rm -i --user $(shell id -u):$(shell id -g) $(K6_NET) -e BASE_URL=$(LOAD_BASE) \
           -e LOAD_SCALE=$(LOAD_SCALE) -e LOAD_MINUTES=$(LOAD_MINUTES) -e LOAD_RUN=$(LOAD_RUN) \
           -v $(CURDIR)/test/load:/scripts -w /scripts $(K6_IMAGE)

load-data: load-data-up
	$(GO) build -o bin/loadkit ./test/load/loadkit
	./bin/loadkit seed -db '$(LOAD_DB)' -base $(LOAD_BASE) -metrics http://127.0.0.1:$(LOAD_METRICS_PORT) \
		-members $(LOAD_MEMBERS) -drops $(LOAD_DROPS) $(if $(filter-out 15432,$(LOAD_PG_PORT)),-force)
	@mkdir -p $(LOAD_DIR)
	@./bin/loadkit capture -db '$(LOAD_DB)' -minutes $(LOAD_MINUTES) -pg-delay-ms $(LOAD_PG_DELAY_MS) -out $(LOAD_DIR) \
		$(if $(filter-out 15432,$(LOAD_PG_PORT)),-force) & capture=$$!; \
	./bin/loadkit streams -streams $(LOAD_STREAMS) -minutes $(LOAD_MINUTES) -out $(LOAD_DIR)/streams.json & streams=$$!; \
	$(LOAD_K6) run --quiet data.js; k6=$$?; \
	wait $$streams; streams=$$?; wait $$capture; capture=$$?; \
	./bin/loadkit summary -dir $(LOAD_DIR); summary=$$?; \
	[ -f $(LOAD_DIR)/summary.md ] && echo "summary: $(LOAD_DIR)/summary.md"; \
	if [ $$k6 -eq 99 ]; then echo "k6: under 99% of requests got the status they should, see the summary"; k6=0; fi; \
	[ $$k6 -eq 0 ] && [ $$streams -eq 0 ] && [ $$capture -eq 0 ] && [ $$summary -eq 0 ]

# Removes the stack and its volumes: everything the seeder wrote goes with them.
load-data-down:
	$(LOAD_COMPOSE) down -v

# Installs the dashboard's dependencies from the lockfile, which pins every package. The Node line
# itself is pinned by package.json's engines entry, which web/.npmrc promotes from a warning to an
# npm ci failure, so this target, the Dockerfile's web stage and CI all run the same major.
web-deps:
	cd $(WEB) && npm ci

# Vite writes into internal/web/dist, which it empties first, .gitkeep included. A plugin in
# vite.config.ts puts that file back after every build, however the build was started, so the embed
# pattern still has something to match in a checkout whose build is later removed.
web:
	cd $(WEB) && npm run build

web-test:
	cd $(WEB) && npm test

web-lint:
	cd $(WEB) && npm run lint

# The dashboard's API types. openapi-typescript turns api/openapi.yaml into web/src/api/schema.d.ts,
# and web/src/api/types.ts names its shapes as aliases of that file, so a response the server changes
# is a type error in the dashboard rather than a transcription somebody forgot. Run it after make
# openapi. The file is checked in because the Dockerfile's web stage has no Go to produce the document.
# web/package.json's overrides entry is deliberate: openapi-typescript 7 declares a TypeScript 5 peer,
# and it is overridden to this project's TypeScript 6, which generates the same file. Removing the
# override makes npm install refuse the dependency with a peer conflict.
web-api-types:
	cd $(WEB) && npm run api-types

# The drift gate for the file above, the dashboard's half of openapi-check: that one keeps the
# document honest to the route table, this one keeps the types honest to the document.
web-api-types-check: web-api-types
	git diff --exit-code -- $(WEB)/src/api/schema.d.ts

# dev runs the Go server on 8080 against the Compose Postgres (make compose-backends first) and Vite on 5173; open http://drop.localhost:5173. Vite proxies the
# API to the Go server, so both hot reload and real responses are available. Stop with Ctrl-C.
dev: build
	@trap 'kill 0' EXIT; ./bin/dropshelf-server serve --config deploy/dev/config.yaml & cd $(WEB) && npm run dev

# The pin script's browser tests (internal/serve/pins_assets/pins.js), in Chromium, Firefox and WebKit
# against a stand-in dashboard and drop host on local ports (test/pins/server.mjs). They need no stack.
pins-test:
	cd test/pins && npm ci && npx playwright test
