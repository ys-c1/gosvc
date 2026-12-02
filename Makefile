GO ?= go

.PHONY: all test recon

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 金额元/分同名歧义分析：由场景规格生成确定性调用日志，再重放并与对账台账比对，
# 刷新 analysis/out/ 下的 metrics.json 与三张 Markdown 表。
recon:
	$(GO) run ./analysis/cmd/gencalldata
	$(GO) run ./analysis/cmd/amountrecon
