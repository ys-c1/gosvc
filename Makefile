GO ?= go
PYTHON ?= python3

.PHONY: all test tzexp oracle figures tz-all

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 时区调度重复执行实验：生成日志与全部对账表，Go 闸门比对 artifacts/tz_review.json
tzexp:
	$(GO) run ./cmd/tzexp

# 独立 Python 预言机（仅标准库，-I 隔离模式）
oracle:
	$(PYTHON) -I artifacts/tzbench/oracle_check.py 2>&1 | tee artifacts/results/oracle-check.txt

# 证据图
figures:
	$(PYTHON) artifacts/scripts/make_figures.py

# 一键全流程：测试 → 实验 → 预言机 → 图
tz-all: test tzexp oracle figures
