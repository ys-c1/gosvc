GO ?= go

.PHONY: all test poolsim

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

poolsim:
	$(GO) run ./cmd/poolsim
