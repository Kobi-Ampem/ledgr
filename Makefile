GO ?= go

.PHONY: build test vet race

build:
	$(GO) build -o bin/ ./cmd/...

vet:
	$(GO) vet ./...

# Tests start their own throwaway Postgres unless LEDGR_TEST_DSN is set.
test: vet
	$(GO) test -count=1 ./...

race:
	$(GO) test -race -count=1 ./...
