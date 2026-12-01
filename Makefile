GO ?= go

.PHONY: all test vet bodylab verify

all: test

vet:
	$(GO) vet ./...

test: vet
	$(GO) test ./... -count=1

# 请求体上限评估：四格切片解析 + 真实网关四组日志核对 + 慢连接占用 + 区间反解
bodylab:
	$(GO) run ./cmd/bodylab --dir artifacts/bodylab --n 10

# 平台/CI 一键校验：静态检查 + 全量测试 + 实验对账（声明检查必须全过，失败退出码 2）
verify: test bodylab
