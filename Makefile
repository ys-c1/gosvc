GO ?= go

.PHONY: all test budget-bench budget-test

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 三层预算分配四方案压测，产物写到 artifacts/budget/
budget-bench:
	$(GO) run ./cmd/budgetbench -out artifacts/budget

# 预算传播不变量单测
budget-test:
	$(GO) test ./internal/budget/ -v
