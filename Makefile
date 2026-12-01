GO ?= go

.PHONY: all test vet drainlab drainlive verify

all: test

vet:
	$(GO) vet ./...

test: vet
	$(GO) test ./... -count=1

# 四组长轮询停机核对：真实套接字证据 + 虚拟时钟四组回放 + 网关记录/对账产物
drainlab:
	$(GO) run ./cmd/drainlab

# 仅跑真实回环套接字的停机顺序证据
drainlive:
	$(GO) run ./cmd/drainlive

# 平台/CI 一键校验：静态检查 + 全量测试 + 四组核对（声明检查必须全过）
verify: test drainlab
