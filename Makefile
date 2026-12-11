.PHONY: build install test lint check

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/lukaszraczylo/agent-collab/internal/cli.version=$(VERSION)

build:
	go build -ldflags '$(LDFLAGS)' -o bin/collab ./cmd/collab

test:
	go test -race ./...

lint:
	golangci-lint run ./...
	gosec -quiet -tests ./...

check: test lint

install: build
	install -m 0755 bin/collab $(shell go env GOBIN)/collab
