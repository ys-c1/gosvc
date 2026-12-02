GO ?= go

.PHONY: all test warmup

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

warmup:
	$(GO) run ./cmd/warmlab
