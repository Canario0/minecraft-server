VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_IMAGE := golang:1.27

.PHONY: build vet test test-linux e2e slowest

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o mcsctl ./cmd/mcsctl

vet:
	go vet ./...

test:
	go test -race ./...

# The slowest tests and the time of each package: make slowest PKG=./internal/daemon/
PKG ?= ./...
slowest:
	go test -race -json -count=1 $(PKG) | go run scripts/slowest.go -n 20

# Read-only, so that nothing in the folder changes or gets another owner. --init collects
# the processes that the tests leave without a parent, like any system does.
test-linux:
	docker run --rm --init -v "$(CURDIR)":/src:ro -w /src $(GO_IMAGE) sh scripts/test-linux.sh

# A real Fabric server under a real systemd, in a container that is removed at the end.
# It needs Docker and the network, and accepts Minecraft's EULA for that server.
e2e:
	sh scripts/e2e.sh
