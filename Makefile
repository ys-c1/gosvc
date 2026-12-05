GO ?= go

.PHONY: all test reportcheck

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

reportcheck:
	$(GO) run ./cmd/reportcheck -out artifacts/report-reconciliation.md
