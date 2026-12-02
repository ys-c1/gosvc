GO ?= go

.PHONY: all test cti

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 需要本地 PostgreSQL；默认 DSN 见 experiments/cti/main.go。
cti:
	cd experiments/cti && $(GO) run . -trials 50 -jitter 20ms -biz 2ms -out ../../reports/cti/data
	cd experiments/cti && $(GO) run ./logcheck -runs ../../reports/cti/data/runs.json -out ../../reports/cti/data -from 0
