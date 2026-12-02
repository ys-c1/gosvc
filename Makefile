GO ?= go
PY ?= python3

.PHONY: all test connlab charts analysis

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 连接池 × 事务内远程调用实验：生成 artifacts/data 下的对账数据
connlab:
	$(GO) run ./cmd/connlab -out artifacts/data

# 依据 artifacts/data 画监控曲线到 artifacts/charts（需要 matplotlib）
charts:
	$(PY) scripts/plot_pool_curves.py --data artifacts/data --out artifacts/charts

# 一键复现：跑仿真 -> 画曲线
analysis: connlab charts
