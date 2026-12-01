GO ?= go
PYTHON ?= python3

.PHONY: all test bench analyze plot

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 幂等表压测：4 组读写比 × 4 分片数 × 2 扫描周期 + 基线/时间堆对照
bench:
	$(GO) run ./cmd/idembench

# 可行域数值化 + 反判对识别（依赖 bench 产物）
analyze:
	$(GO) run ./cmd/feasible
	$(GO) run ./cmd/analyze

# 两张分析图（依赖 bench 产物）
plot:
	$(PYTHON) -P artifacts/analysis/plot.py

# 一键复现全部分析产物
report: bench analyze plot
