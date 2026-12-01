GO ?= go

.PHONY: all test reconcile pgcheck

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 运行快照隔离证明 + 四组并发矩阵，产物写入 artifacts/
reconcile:
	$(GO) run ./cmd/reconcile all --out artifacts

# 可选：真实 PostgreSQL 交叉验证（需要可用 PG，见 tools/pgcheck/README.md）
pgcheck:
	cd tools/pgcheck && $(GO) run . --out ../../artifacts/pg --duration 4s
