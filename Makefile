VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_IMAGE := golang:1.27

.PHONY: build vet test test-linux e2e

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o mcsctl ./cmd/mcsctl

vet:
	go vet ./...

test:
	go test -race ./...

# Read-only, so that nothing in the folder changes or gets another owner. --init collects
# the processes that the tests leave without a parent, like any system does. The tests
# take about 1.5 GB; with a limit, a test that takes too much is ended, and not the
# machine that runs them.
test-linux:
	docker run --rm --init --memory 8g --memory-swap 8g --pids-limit 4096 \
		-v "$(CURDIR)":/src:ro -w /src $(GO_IMAGE) sh scripts/test-linux.sh

# A real Fabric server under a real systemd, in a container that is removed at the end.
# It needs Docker and the network, and accepts Minecraft's EULA for that server.
e2e:
	sh scripts/e2e.sh
