.PHONY: build build-linux fmt-check vet test test-race conformance bundle check-bundles ci release

GO ?= go
GO_RUN = env -u GOROOT GOCACHE=$${TMPDIR:-/tmp}/hostctl-go-cache $(GO)
VERSION ?= $(shell git describe --tags --always --dirty)
DIST_DIR ?= dist

build:
	GOOS=darwin GOARCH=arm64 $(GO_RUN) build ./cmd/hostctl

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -o $${TMPDIR:-/tmp}/hostctl-linux-amd64 ./cmd/hostctl

fmt-check:
	@unformatted=$$(gofmt -l cmd internal scripts); if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	$(GO_RUN) vet ./...

test:
	$(GO_RUN) test ./...

test-race:
	$(GO_RUN) test -race ./internal/app/ ./internal/lock/ ./internal/configsource/

conformance:
	$(GO_RUN) test ./internal/conformance/

# Record a comparison bundle from a committed recipe. RECIPE and OUT are
# required; the recipe must be committed first, since a tolerance is only
# "fixed before the run" if it was in version control before the run.
bundle:
	@test -n "$(RECIPE)" || { echo "usage: make bundle RECIPE=docs/comparison/<host>.recipe.json OUT=docs/comparison/<host>-<UTC>.bundle.json"; exit 2; }
	@test -n "$(OUT)" || { echo "usage: make bundle RECIPE=... OUT=..."; exit 2; }
	$(GO_RUN) run ./scripts/bundle record --recipe "$(RECIPE)" --out "$(OUT)"

# Re-check every bundle already recorded in the repository. A bundle that stops
# conforming because the schema moved is a breaking change to recorded evidence.
check-bundles:
	@set -e; found=0; for bundle in docs/comparison/*.bundle.json; do \
		[ -e "$$bundle" ] || continue; found=1; \
		$(GO_RUN) run ./scripts/check-bundle "$$bundle"; \
	done; \
	if [ "$$found" = 0 ]; then echo "no recorded bundles in docs/comparison/"; fi

ci: fmt-check build build-linux vet test test-race check-bundles

release:
	mkdir -p "$(DIST_DIR)"
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X hostctl/internal/app.Version=$(VERSION)" -o "$(DIST_DIR)/hostctl_$(VERSION)_darwin_arm64" ./cmd/hostctl
	@if command -v codesign >/dev/null 2>&1; then codesign --force --sign - "$(DIST_DIR)/hostctl_$(VERSION)_darwin_arm64"; fi
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X hostctl/internal/app.Version=$(VERSION)" -o "$(DIST_DIR)/hostctl_$(VERSION)_linux_amd64" ./cmd/hostctl
	cd "$(DIST_DIR)" && shasum -a 256 "hostctl_$(VERSION)_darwin_arm64" "hostctl_$(VERSION)_linux_amd64" > SHA256SUMS
