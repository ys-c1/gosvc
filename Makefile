GO ?= go

.PHONY: all test audit-lab audit-test

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 鉴权/限流顺序 × 审计落点实验：20,000 请求、1,000 抽样，
# 产物写入 artifacts/audit_order/（可用 `make audit-lab OUT=/tmp/xxx` 改目录）。
audit-lab:
	$(GO) run ./cmd/auditlab $(OUT)

# 只跑审计顺序实验的回归断言（含核心数字锁定）。
audit-test:
	$(GO) test ./internal/audit/... ./cmd/auditlab/... -v
