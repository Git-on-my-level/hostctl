.PHONY: check check-doc-links build build-linux fmt-check vet staticcheck test test-scripts test-race test-linux conformance bundle check-bundles example-bundle check-secrets check-publishable ci ci-darwin release release-darwin release-linux hooks merge-pr main-status main-check

GO ?= go
# A loaded host has measured 648s in internal/app; retain a finite per-package
# deadline with margin for contention, including the race and container suites.
TEST_TIMEOUT ?= 30m
GO_RUN = env -u GOROOT GOCACHE=$${TMPDIR:-/tmp}/hostctl-go-cache $(GO)
# Tests run against a throwaway HOME, so they never read this host's real
# runtime locks or state, and a TMPDIR resolved past any symlink (macOS /var),
# because salvage refuses symlinked ancestors. The module cache stays shared.
# This is the second layer: every test binary also isolates itself in TestMain
# (internal/testhome), so a bare `go test ./...` or an editor's run button is
# as safe as `make test`, and a test package without that TestMain fails
# TestEveryTestPackageUsesTestHome.
TEST_ENV = home=$$(mktemp -d "$${TMPDIR:-/tmp}/hostctl-test-home.XXXXXX") && trap 'rm -rf "$$home"' EXIT && \
	modcache=$$($(GO) env GOMODCACHE) && gopath=$$($(GO) env GOPATH) && tmp=$$(cd "$${TMPDIR:-/tmp}" && pwd -P)/ && \
	env -u GOROOT TMPDIR="$$tmp" GOCACHE="$${TMPDIR:-/tmp}/hostctl-go-cache" GOMODCACHE="$$modcache" GOPATH="$$gopath" HOME="$$home"
BUILD_REVISION := $(shell git rev-parse HEAD)
BUILD_MODIFIED := $(shell test -z "$$(git status --porcelain --untracked-files=no)" && echo false || echo true)
VERSION ?= $(shell git describe --tags --always --dirty)
DIST_DIR ?= dist
DARWIN_ARCH ?= arm64
CODESIGN_IDENTIFIER ?= dev.hostctl.hostctl
CODESIGN_IDENTITY ?= auto
export CODESIGN_IDENTIFIER CODESIGN_IDENTITY

build:
	GOOS=darwin GOARCH=arm64 $(GO_RUN) build ./cmd/hostctl

# The fast pre-push gates, available as a single local check.
check: fmt-check vet staticcheck test test-scripts check-secrets check-doc-links

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -o $${TMPDIR:-/tmp}/hostctl-linux-amd64 ./cmd/hostctl

fmt-check:
	@unformatted=$$(gofmt -l cmd internal scripts); if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	$(GO_RUN) vet ./...

# The linter is built once for this machine and then reads the tree as each
# supported platform, because build tags hide files from either one alone.
# The version is pinned so a new release cannot turn the gate red by itself.
STATICCHECK_VERSION ?= v0.8.2
staticcheck:
	@bin="$$(cd "$${TMPDIR:-/tmp}" && pwd -P)/hostctl-tools/staticcheck-$(STATICCHECK_VERSION)" && \
		{ test -x "$$bin/staticcheck" || GOBIN="$$bin" $(GO_RUN) install honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION); } && \
		for os in darwin linux; do \
			echo "staticcheck GOOS=$$os"; \
			env -u GOROOT GOOS=$$os GOCACHE="$${TMPDIR:-/tmp}/hostctl-go-cache" "$$bin/staticcheck" ./... || exit 1; \
		done

test:
	@echo "Go test per-package timeout: $(TEST_TIMEOUT)"
	@$(TEST_ENV) $(GO) test -timeout=$(TEST_TIMEOUT) ./...

# test-fast is a contributor tier, not a gate: -short leaves out the slowest
# tests of the packages that set the suite's wall-clock time (the list and how
# it was chosen: internal/testhome/short.go). make test, check, ci, ci-darwin,
# ci-linux, test-linux and the pre-push hook always run the full suite.
.PHONY: test-fast
test-fast:
	@echo "Go test per-package timeout: $(TEST_TIMEOUT); -short skips the slow tests listed in internal/testhome/short.go (make test runs them)"
	@$(TEST_ENV) $(GO) test -short -timeout=$(TEST_TIMEOUT) ./...

test-scripts:
	PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p "test_*.py"

# Fails when a relative Markdown link points at a file that does not exist.
# test-scripts also runs it over the tree, so the pre-push hook and the Linux
# container suite enforce it without a separate step.
check-doc-links:
	PYTHONDONTWRITEBYTECODE=1 python3 scripts/check_doc_links.py

test-race:
	@echo "Go race test per-package timeout: $(TEST_TIMEOUT)"
	@$(TEST_ENV) $(GO) test -timeout=$(TEST_TIMEOUT) -race ./internal/app/ ./internal/lock/ ./internal/configsource/ ./internal/workspace/ ./internal/claims/ ./internal/judgment/ ./internal/maintenance/ ./internal/localstate/ ./internal/boundedexec/ ./internal/storage/eval/

conformance:
	$(GO_RUN) test ./internal/conformance/

# Record a comparison bundle from a committed recipe. RECIPE and OUT are
# required; the recipe must be committed first, since a tolerance is only
# "fixed before the run" if it was in version control before the run. A host
# owner records from a recipe committed in their private config repository and
# writes OUT next to it there; see docs/comparison/README.md.
bundle:
	@test -n "$(RECIPE)" || { echo "usage: make bundle RECIPE=<config-repo>/comparison/<name>.recipe.json OUT=<config-repo>/comparison/<name>-<UTC>.bundle.json"; exit 2; }
	@test -n "$(OUT)" || { echo "usage: make bundle RECIPE=... OUT=..."; exit 2; }
	$(GO_RUN) run ./scripts/bundle record --recipe "$(RECIPE)" --out "$(OUT)"

# Re-check every bundle under BUNDLES, which defaults to the worked example in
# this repository. Point it at the comparison directory of a private config
# repository to re-verify real-host evidence. A bundle that stops conforming
# because the schema moved is a breaking change to recorded evidence, and a
# directory with no bundles fails rather than passing vacuously.
BUNDLES ?= docs/comparison
check-bundles:
	$(GO_RUN) run ./scripts/check-bundle "$(BUNDLES)"

# Re-record the worked example from the committed HEAD inside a disposable
# Linux container. The container gets a clone of HEAD, so the recorder can see
# that the recipe was committed before the run; commit any recipe change first.
# The new bundle and its .raw/ sidecar are written to docs/comparison/.
example-bundle:
	@test -n "$(CONTAINER)" || { echo "example-bundle needs docker or podman"; exit 2; }
	@set -e; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	git bundle create "$$tmp/src.bundle" HEAD; \
	$(CONTAINER) run --rm -i -e GOCACHE=/tmp/gocache -e HOME=/tmp $(LINUX_IMAGE) sh -c '\
		set -e; cat > /tmp/src.bundle; git -c advice.detachedHead=false clone -q /tmp/src.bundle /src/hostctl >&2; cd /src/hostctl; \
		go build -o /opt/hostctl/bin/hostctl ./cmd/hostctl >&2; \
		sh scripts/comparison/example-census-fixture.sh >&2; \
		out=docs/comparison/example-census-$$(date -u +%Y%m%dT%H%M%SZ).bundle.json; \
		go run ./scripts/bundle record --recipe docs/comparison/example-census.recipe.json --out "$$out" >&2; \
		tar -cf - "$$out" "$${out%.json}.raw"' < "$$tmp/src.bundle" > "$$tmp/out.tar"; \
	tar -xf "$$tmp/out.tar" -C .

# Scan tracked repository text for credential material. The scanner prints
# locations and rule names only, never the matched value.
check-secrets:
	scripts/check-secrets.sh

# Scan every commit a public push of PUBLISH_REV would publish (SPEC §14.1).
# Removing a file from the tree leaves it in earlier commits, so this is the
# gate before the repository is first made public. It reads every ref by
# default, so run it in a clone that holds every branch, tag and pull-request
# ref; PUBLISH_REV=<rev> narrows it to one revision's ancestors.
# A finding that is not a live credential is recorded, one line at a time, in
# scripts/history-exceptions.txt. It is not part of `make ci`: it reads every
# commit, which takes many minutes.
PUBLISH_REV ?= --all
check-publishable:
	scripts/check-secrets.sh --history "$(PUBLISH_REV)"

# M0L criterion 1 is that the same tests pass unchanged on Darwin and Linux.
# Building for Linux does not check that; only running there does. This target
# runs the whole suite inside a Linux container against a clean copy of the tree.
# It is what caught a fixture that committed with the developer's ambient global
# git identity and could never have worked on a host without one.
#
# LINUX_IMAGE is overridable for a pinned or mirrored toolchain image.
LINUX_IMAGE ?= golang:1.26
CONTAINER ?= $(shell command -v docker 2>/dev/null || command -v podman 2>/dev/null)

test-linux:
	@test -n "$(CONTAINER)" || { echo "test-linux needs docker or podman: the Linux half of the contract cannot be checked from Darwin alone."; echo "Run 'make ci-darwin' to run only the gates this machine can honestly check."; exit 2; }
	@# Stream the tree instead of bind-mounting it: Docker Desktop cannot mount
	@# worktrees on volumes outside its file-sharing allowlist.
	@# The toolchain image ships no /etc/machine-id, the only place Linux reads
	@# the host id from. Without one the storage-init flow skips itself, so the
	@# container gets a fixed id and that flow is exercised.
	@# The suite runs as root, which may read every process. The storage and app
	@# packages then run again as an ordinary account, for which the container's
	@# root-owned processes are unreadable: that is the only run that exercises
	@# removal the way an ordinary user gets it.
	COPYFILE_DISABLE=1 tar --no-xattrs -cf - . | $(CONTAINER) run --rm -i -e GOCACHE=/tmp/gocache -e HOME=/tmp -e TEST_TIMEOUT="$(TEST_TIMEOUT)" $(LINUX_IMAGE) \
		sh -c 'mkdir /work && tar -xf - -C /work && cd /work && { test -s /etc/machine-id || echo 0123456789abcdef0123456789abcdef > /etc/machine-id; } && go vet ./... && echo "Go test per-package timeout: $$TEST_TIMEOUT" && go test -timeout="$$TEST_TIMEOUT" ./... && useradd -m -u 1000 hostctl-test && chown -R hostctl-test /work /tmp/gocache && su hostctl-test -c "umask 022 && cd /work && PATH=$$PATH HOME=/home/hostctl-test GOCACHE=/tmp/gocache go test -timeout=$$TEST_TIMEOUT ./internal/storage/... ./internal/app/..." && PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s scripts -p "test_*.py"'

# ci-darwin is every gate this machine can check by itself. ci adds the Linux
# run, because a tool that claims to work on a fleet has to be tested on more
# than one of its members.
ci-darwin: fmt-check build build-linux vet staticcheck test test-scripts test-race check-bundles check-secrets check-doc-links

ci: ci-darwin test-linux

# ci-linux is the Linux half run natively, for a Linux host or CI runner that
# is already the platform test-linux reaches through a container. On macOS keep
# using test-linux. The platform-independent gates run in ci-darwin.
.PHONY: ci-linux
ci-linux: vet test test-scripts

# A native Darwin runner is required; cross-compiling without CGO strips Keychain.
release: release-darwin release-linux
	cd "$(DIST_DIR)" && shasum -a 256 "hostctl_$(VERSION)_darwin_$(DARWIN_ARCH)" "hostctl_$(VERSION)_linux_amd64" > SHA256SUMS

release-darwin:
	@test "$$(uname -s)" = Darwin || { echo "release-darwin requires macOS with Xcode command-line tools and CGO; refusing a reduced Keychain build"; exit 2; }
	mkdir -p "$(DIST_DIR)"
	@set -e; stage=$$(mktemp -d "$(DIST_DIR)/.hostctl-release.XXXXXX"); \
		trap 'rm -rf "$$stage"' EXIT; \
		binary="$$stage/hostctl_$(VERSION)_darwin_$(DARWIN_ARCH)"; \
		CGO_ENABLED=1 GOOS=darwin GOARCH=$(DARWIN_ARCH) $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X github.com/Git-on-my-level/hostctl/internal/app.Version=$(VERSION) -X github.com/Git-on-my-level/hostctl/internal/app.BuildRevision=$(BUILD_REVISION) -X github.com/Git-on-my-level/hostctl/internal/app.BuildModified=$(BUILD_MODIFIED)" -o "$$binary" ./cmd/hostctl; \
		python3 scripts/sign_darwin_release.py --identifier "$$CODESIGN_IDENTIFIER" --identity="$$CODESIGN_IDENTITY" "$$binary"; \
		"$$binary" version --verbose > "$$stage/version.json"; \
		python3 scripts/check_native_release.py < "$$stage/version.json"; \
		mv -f "$$binary" "$(DIST_DIR)/"

# The only sanctioned merge path: runs `make ci` on the PR head merged into the
# current main in a throwaway worktree, records hostctl/make-ci on the head and
# merges only on success. MERGE_PR_FLAGS may carry --dry-run or --fixes-main.
merge-pr:
	@test -n "$(PR)" || { echo "usage: make merge-pr PR=<number> [MERGE_PR_FLAGS='--dry-run --fixes-main']"; exit 2; }
	scripts/merge-pr.sh $(MERGE_PR_FLAGS) "$(PR)"

# Exit 0 only when main's tip carries a passing hostctl/make-ci record.
main-status:
	@scripts/merge-pr.sh --main-status

# Run make ci on main's tip and record the result there, so a red main is
# recorded red. Run after any merge that bypassed merge-pr.
main-check:
	scripts/merge-pr.sh --check-main

hooks:
	git config core.hooksPath .githooks
	@echo "hooks installed: core.hooksPath=.githooks — pre-push checks now gate pushes in this checkout"

release-linux:
	mkdir -p "$(DIST_DIR)"
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X github.com/Git-on-my-level/hostctl/internal/app.Version=$(VERSION) -X github.com/Git-on-my-level/hostctl/internal/app.BuildRevision=$(BUILD_REVISION) -X github.com/Git-on-my-level/hostctl/internal/app.BuildModified=$(BUILD_MODIFIED)" -o "$(DIST_DIR)/hostctl_$(VERSION)_linux_amd64" ./cmd/hostctl
