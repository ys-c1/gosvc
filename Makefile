GO ?= go
PYTHON ?= python3

.PHONY: all test recon audit

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 跨库报表证据实验室：生成慢查询日志并实跑全部矩阵/扫描/压力实验，产物在 artifacts/crossdb
recon:
	mkdir -p artifacts/crossdb
	bash -o pipefail -c '$(GO) run ./cmd/crosslab -out artifacts/crossdb 2>&1 | tee artifacts/crossdb/run_log.txt'

# 独立逐条审计（仅标准库；-I 隔离用户站点与当前目录注入）
audit:
	$(PYTHON) -I analysis/audit_crossdb.py --dir artifacts/crossdb
