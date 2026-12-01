GO ?= go

.PHONY: all test recon

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 四组补偿回查对账：N=0/1/3/5，重试间隔 200ms
recon:
	$(GO) run ./cmd/recon
