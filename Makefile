# Makefile mirrors the justfile. `just` is the primary task runner; this exists
# for contributors who prefer make. Keep the two in sync.

BINARY   := mudflaps
PKG      := ./...
IMAGE    := ghcr.io/intentius/mudflaps
VERSION  := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.version=$(VERSION)

.PHONY: build test race test-docker lint cover docker run tidy fmt docs-build docs-serve release

build:
	go build -ldflags "$(LDFLAGS)" -o $(BINARY) ./cmd/mudflaps

test:
	go test $(PKG)

race:
	go test -race $(PKG)

# Integration tests of the docker backend against the local Docker daemon.
test-docker:
	go test -tags docker -count=1 -run Integration ./internal/backend/docker/ ./internal/server/

lint:
	golangci-lint run $(PKG)

cover:
	go test -race -coverprofile=coverage.out $(PKG)
	go tool cover -func=coverage.out | tail -1

docker:
	docker build -t $(IMAGE):$(VERSION) .

run: build
	./$(BINARY)

tidy:
	go mod tidy

fmt:
	gofmt -w .

docs-build:
	mkdocs build --strict

docs-serve:
	mkdocs serve

# Start a release: preflight, then dispatch the Release workflow, where chant
# cuts and publishes vV. Usage: make release V=0.6.0
# (`just release 0.2.0` is the primary path; see RELEASING.md.)
release:
	@test -n "$(V)" || { echo "usage: make release V=X.Y.Z"; exit 1; }
	@test -z "$$(git status --porcelain)" || { echo "working tree not clean"; exit 1; }
	@test "$$(git rev-parse --abbrev-ref HEAD)" = "main" || { echo "not on main"; exit 1; }
	git pull --ff-only origin main
	@grep -q "## \[$(V)\]" CHANGELOG.md || { echo "CHANGELOG.md has no '## [$(V)]' section"; exit 1; }
	go build ./... && go vet ./... && test -z "$$(gofmt -l .)" && go test ./...
	gh workflow run publish.yml --repo INTENTIUS/mudflaps --ref main -f label=$(V)
