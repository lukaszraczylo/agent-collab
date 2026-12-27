.PHONY: build install test lint check test-git-floor lean

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/lukaszraczylo/agent-collab/internal/cli.version=$(VERSION)

build:
	go build -ldflags '$(LDFLAGS)' -o bin/collab ./cmd/collab

test:
	go test -race -timeout 30m ./...

lint:
	golangci-lint run ./...
	gosec -quiet -tests ./...

check: test lint

# Install to GOBIN, else GOPATH/bin. Override with BINDIR=<dir>.
BINDIR ?= $(or $(shell go env GOBIN),$(shell go env GOPATH)/bin)

install: build
	mkdir -p '$(BINDIR)'
	install -m 0755 bin/collab '$(BINDIR)/collab'
	@echo 'installed $(BINDIR)/collab'

# Runs the tests against the oldest supported git, in a container.
test-git-floor:
	scripts/test-git-floor.sh

# Builds the Lean models and audits their axioms. Needs elan and a prebuilt Mathlib cache
# (`cd lean4 && lake exe cache get`). Never compiles Mathlib.
lean:
	cd lean4 && lake build && lake env lean scripts/Axioms.lean
	lean4/scripts/check_currency.sh
