GO ?= go

.PHONY: all test report

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 生成四组依赖的启动顺序对照报告（含启动日志抽检）。
report:
	$(GO) run ./cmd/startupreport > docs/startup-report.md
	@echo docs/startup-report.md
