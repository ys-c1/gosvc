GO ?= go

.PHONY: all test degrade

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

degrade:
	$(GO) run ./cmd/degrade
