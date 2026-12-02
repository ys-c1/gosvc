GO ?= go
PY ?= python3

.PHONY: all test lab audit

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 环调用放大实验台：生成四组环长台账与对账产物到 artifacts/ringlab/
lab:
	$(GO) run ./cmd/ringlab

# 独立审计器：不依赖 Go 对账代码，逐条复算落盘记录
audit:
	$(PY) -I artifacts/ringlab/verify.py artifacts/ringlab
