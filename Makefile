.PHONY: build build-linux fmt-check vet test test-race conformance ci release

GO ?= go
GO_RUN = env -u GOROOT GOCACHE=$${TMPDIR:-/tmp}/hostctl-go-cache $(GO)
VERSION ?= $(shell git describe --tags --always --dirty)
DIST_DIR ?= dist

build:
	GOOS=darwin GOARCH=arm64 $(GO_RUN) build ./cmd/hostctl

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -o $${TMPDIR:-/tmp}/hostctl-linux-amd64 ./cmd/hostctl

fmt-check:
	@unformatted=$$(gofmt -l cmd internal); if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	$(GO_RUN) vet ./...

test:
	$(GO_RUN) test ./...

test-race:
	$(GO_RUN) test -race ./internal/app/ ./internal/lock/ ./internal/configsource/

conformance:
	$(GO_RUN) test ./internal/conformance/

ci: fmt-check build build-linux vet test test-race

release:
	mkdir -p "$(DIST_DIR)"
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X hostctl/internal/app.Version=$(VERSION)" -o "$(DIST_DIR)/hostctl_$(VERSION)_darwin_arm64" ./cmd/hostctl
	@if command -v codesign >/dev/null 2>&1; then codesign --force --sign - "$(DIST_DIR)/hostctl_$(VERSION)_darwin_arm64"; fi
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -trimpath -buildvcs=false -ldflags "-s -w -X hostctl/internal/app.Version=$(VERSION)" -o "$(DIST_DIR)/hostctl_$(VERSION)_linux_amd64" ./cmd/hostctl
	cd "$(DIST_DIR)" && shasum -a 256 "hostctl_$(VERSION)_darwin_arm64" "hostctl_$(VERSION)_linux_amd64" > SHA256SUMS
