GO ?= go
PY ?= python3

.PHONY: all test audit check

all: test

test:
	$(GO) vet ./...
	$(GO) test -count=1 ./...

# audit：跑四组探针周期确定性回放 + 发布记录核对，再用独立 Python 脚本复算对账。
# 任一步失败（含核对不通过 / 两边数字不一致）都会让 make audit 退出非零。
audit:
	$(GO) run ./cmd/probeaudit -data-dir analysis/data -out artifacts
	$(PY) -I analysis/reconcile_check.py --data analysis/data --artifacts artifacts

# check：交付前一键全量验证（vet + 全部测试 + 审计 + 独立复核）。
check: test audit
