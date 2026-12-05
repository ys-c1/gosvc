GO ?= go

.PHONY: all test recon data

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 幂等键来源分析：由场景规格确定性生成四组点击会话数据，
# 再用真实 api.App + idem.Store 跑矩阵并与订单日志对账，刷新 analysis/out/ 产物。
data:
	$(GO) run ./analysis/cmd/genclickdata

recon: data
	$(GO) run ./analysis/cmd/idemrecon
