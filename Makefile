.PHONY: build vet test ci

GO ?= go
GO_RUN = env -u GOROOT GOCACHE=$${TMPDIR:-/tmp}/hostctl-go-cache $(GO)

build:
	GOOS=darwin GOARCH=arm64 $(GO_RUN) build ./cmd/hostctl

vet:
	$(GO_RUN) vet ./...

test:
	$(GO_RUN) test ./...

ci: build vet test
