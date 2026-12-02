GO ?= go

.PHONY: all test race lostwrite audit

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

race:
	$(GO) test -race -count=1 ./...

lostwrite:
	$(GO) run ./cmd/lostwrite

audit:
	python3 -I tools/audit_ops_log.py artifacts/lostwrite/ops_log.jsonl
