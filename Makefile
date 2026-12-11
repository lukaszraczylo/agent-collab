.PHONY: test lint check

test:
	go test -race ./...

lint:
	golangci-lint run ./...
	gosec -quiet -tests ./...

check: test lint
