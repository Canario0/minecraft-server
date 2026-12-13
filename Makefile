VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_IMAGE := golang:1.27

.PHONY: build vet test test-linux

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o mcsctl ./cmd/mcsctl

vet:
	go vet ./...

test:
	go test -race ./...

test-linux:
	docker run --rm -v "$(CURDIR)":/src -w /src $(GO_IMAGE) go test ./...
