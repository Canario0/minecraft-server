VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_IMAGE := golang:1.27
GORELEASER_IMAGE := goreleaser/goreleaser:v2.20.6@sha256:c936fa7223dad39e2f0dfee643bfc14d14a55acc96ae8a7bc68f02633e24a223
DEBIAN_IMAGE := debian:13
# In a git worktree the repository is elsewhere, and GoReleaser needs it.
GIT_COMMON = $(abspath $(shell git rev-parse --git-common-dir 2>/dev/null || echo .git))

.PHONY: build vet test test-linux e2e slowest deb deb-check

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
# the processes that the tests leave without a parent, like any system does. The runner of
# GitHub for this repository has 2 CPUs and 7 GB, and the tests take about 1.5 GB. With
# twice that as a limit, a test that takes too much is ended early, and not the machine.
# SYS_NICE lets root give a process more priority, as a test does.
test-linux:
	docker run --rm --init --memory 3g --memory-swap 3g --pids-limit 4096 --cap-add SYS_NICE \
		-v "$(CURDIR)":/src:ro -w /src $(GO_IMAGE) sh scripts/test-linux.sh

# A real Fabric server under a real systemd, in a container that is removed at the end.
# It needs Docker and the network, and accepts Minecraft's EULA for that server.
e2e:
	sh scripts/e2e.sh

# The packages for amd64 and arm64, in dist/.
deb:
	docker run --rm --name mcsctl-deb-$$$$ -v "$(CURDIR)":/src -v "$(GIT_COMMON)":"$(GIT_COMMON)":ro -w /src \
		-e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*' \
		$(GORELEASER_IMAGE) release --snapshot --clean --skip=publish

# What the install and remove scripts do, in a Debian without systemd. They print their
# texts with mcsctl, built here for the machine that runs the containers.
deb-check:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version -f '{{.Server.Arch}}') \
		go build -trimpath -o dist/check/mcsctl ./cmd/mcsctl
	docker run --rm --name mcsctl-deb-check-$$$$ -v "$(CURDIR)":/src:ro -w /src -e MCSCTL_REAL=/src/dist/check/mcsctl \
		$(DEBIAN_IMAGE) sh packaging/scripts_test.sh
