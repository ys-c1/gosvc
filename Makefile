GO ?= go

.PHONY: all test evidence reconcile

all: test

test:
	$(GO) vet ./...
	$(GO) test ./... -count=1

evidence:
	$(GO) run ./cmd/evidence --out artifacts

reconcile:
	$(GO) run ./cmd/reconcile
