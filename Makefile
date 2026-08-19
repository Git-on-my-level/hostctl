.PHONY: build build-linux vet test ci

GO ?= go
GO_RUN = env -u GOROOT GOCACHE=$${TMPDIR:-/tmp}/hostctl-go-cache $(GO)

build:
	GOOS=darwin GOARCH=arm64 $(GO_RUN) build ./cmd/hostctl

build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO_RUN) build -o $${TMPDIR:-/tmp}/hostctl-linux-amd64 ./cmd/hostctl

vet:
	$(GO_RUN) vet ./...

test:
	$(GO_RUN) test ./...

ci: build build-linux vet test
