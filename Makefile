.PHONY: lint test test-live build

lint:
	golangci-lint run ./...

test:
	go test -race ./...

# Read-only checks against the real LAN (SSDP search and webOS hello); see docs/TESTING.md.
test-live:
	go test -tags integration -count=1 -v -run Live ./...

build:
	go build -o bin/homie-tv ./cmd/homie-tv
