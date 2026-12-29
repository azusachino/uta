GO = mise exec -- go
GOFMT = mise exec -- gofmt

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X github.com/azusachino/uta/internal/feature/version.Version=$(VERSION) -X github.com/azusachino/uta/internal/feature/version.Commit=$(COMMIT)

# mise points GOBIN at its versioned Go directory, which a Go upgrade deletes.
INSTALL_DIR ?= $(HOME)/go/bin
RUNNER_BIN ?= $(HOME)/.local/bin/uta-runner

.PHONY: check fmt fmt-check test build install install-runner

check: fmt-check
	$(GO) mod tidy -diff
	$(GO) vet ./...
	$(GO) mod verify
	$(GO) test -race ./...
	$(MAKE) build

fmt:
	$(GOFMT) -w cmd internal

fmt-check:
	@files="$$($(GOFMT) -l cmd internal)" || exit $$?; if [ -n "$$files" ]; then printf '%s\n' "$$files"; exit 1; fi

test:
	$(GO) test -race ./...

build:
	mkdir -p bin
	$(GO) build -ldflags "$(LDFLAGS)" -o bin/uta ./cmd/uta

install:
	mise exec -- env GOBIN="$(INSTALL_DIR)" go install -ldflags "$(LDFLAGS)" ./cmd/uta

install-runner: build
	install -d "$(dir $(RUNNER_BIN))"
	install -m 0755 bin/uta "$(RUNNER_BIN).tmp"
	mv -f "$(RUNNER_BIN).tmp" "$(RUNNER_BIN)"
