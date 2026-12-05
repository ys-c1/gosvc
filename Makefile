GO ?= go
PYTHON ?= python3

.PHONY: all test recon charts audit verify

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 过载分级证据实验室：确定性实跑 37 个场景，产物写入 artifacts/overload
recon:
	mkdir -p artifacts/overload/figures
	bash -o pipefail -c '$(GO) run ./cmd/overloadlab -out artifacts/overload 2>&1 | tee artifacts/overload/run_log.txt'

# 由机器产物生成 6 张证据图（需要 matplotlib；中文字体 Noto Sans CJK SC）
charts:
	$(PYTHON) analysis/make_charts.py --dir artifacts/overload

# 独立逐条审计（仅标准库；-I 隔离用户站点与当前目录注入），产出 audit.md/json、reconciliation.md、core-drag.md
audit:
	$(PYTHON) -I analysis/audit_overload.py --dir artifacts/overload

# 一键复现：测试 → 实验 → 图表 → 独立审计
verify: test recon charts audit
