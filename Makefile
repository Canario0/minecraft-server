VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
GO_IMAGE := golang:1.27
GORELEASER := github.com/goreleaser/goreleaser/v2@v2.20.6
DEBIAN_IMAGE := debian:13

.PHONY: build vet test fuzz test-linux e2e e2e-package slowest deb deb-check release screenshots

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o mcsctl ./cmd/mcsctl

vet:
	go vet ./...

# The tests take at most 4 CPUs, so that the machine stays usable while they run. With
# all 10 of a laptop they end in 110 s instead of 145 s, but take 2 GB instead of 1.5 GB
# and every CPU. The runners of GitHub have 2, so there it changes nothing. CPUS is the
# least of 4 and the CPUs of this machine, where go test runs.
CPUS := $(shell n=$$(getconf _NPROCESSORS_ONLN 2>/dev/null || echo 4); [ $$n -lt 4 ] && echo $$n || echo 4)
test:
	go test -race -p $(CPUS) ./...

# New inputs for what reads the files and answers of others: make fuzz FUZZTIME=5m
FUZZTIME ?= 20s
fuzz:
	FUZZTIME=$(FUZZTIME) sh scripts/fuzz.sh

# The slowest tests and the time of each package: make slowest PKG=./internal/daemon/
PKG ?= ./...
slowest:
	go test -race -json -count=1 $(PKG) | go run scripts/slowest.go -n 20

# Read-only, so that nothing in the folder changes or gets another owner. --init collects
# the processes that the tests leave without a parent, like any system does. The runner of
# GitHub for this repository has 2 CPUs and 7 GB. The processes of the tests own at most
# 750 MB, with up to 280 tasks, and the rest that the container counts is the cache of
# files, which the kernel takes back. Some tests need 1 GB free, to learn the commands of
# Minecraft, and others a machine of 2 GB, so with less they fail. With 2 GB and 1024
# tasks as limits, a test that takes too much is ended early, and not the machine. At
# most 4 CPUs, as make test.
# SYS_NICE lets root give a process more priority, as a test does.
# DOCKER_CPUS is the least of 4 and the CPUs that Docker has, which can be fewer than
# those of this machine, as in the virtual machine of Docker Desktop: --cpus cannot ask
# for more.
DOCKER_CPUS = $(shell n=$$(docker info --format '{{.NCPU}}' 2>/dev/null || echo 4); [ $$n -lt 4 ] && echo $$n || echo 4)
test-linux:
	docker run --rm --init --cpus $(DOCKER_CPUS) --memory 2g --memory-swap 2g --pids-limit 1024 --cap-add SYS_NICE -e CI \
		-v "$(CURDIR)":/src:ro -w /src $(GO_IMAGE) sh scripts/test-linux.sh

# A real server of each loader under a real systemd, each in a container that is removed
# at the end, or only one with LOADER=fabric, paper or vanilla. It needs Docker and the
# network, and accepts Minecraft's EULA for those servers.
e2e:
	LOADER=$(LOADER) sh scripts/e2e.sh lifecycle

# The package, installed, upgraded and purged in Debian and Ubuntu, with four versions of
# it built here. Like make e2e, it needs Docker and the network, and accepts the EULA.
e2e-package:
	sh scripts/e2e.sh package

# The packages for amd64 and arm64, in dist/. Their version comes from the last tag, or
# from GORELEASER_CURRENT_TAG if it is set, as in v1.2.3. GoReleaser can need a newer Go
# than go.mod, and GOTOOLCHAIN=auto gets it where only the installed one is allowed, as
# in CI.
deb:
	sh scripts/completions.sh
	GOTOOLCHAIN=auto go run $(GORELEASER) release --snapshot --clean --skip=publish

# The release of the tag of this commit, on GitHub. The workflow Release runs it, after
# scripts/completions.sh, which runs mcsctl: here is the token.
release:
	GOTOOLCHAIN=auto go run $(GORELEASER) release --clean

# What the install and remove scripts do, in a Debian without systemd. They print their
# texts with mcsctl, built here for the machine that runs the containers.
deb-check:
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version -f '{{.Server.Arch}}') \
		go build -trimpath -o dist/check/mcsctl ./cmd/mcsctl
	docker run --rm --name mcsctl-deb-check-$$$$ -v "$(CURDIR)":/src:ro -w /src -e MCSCTL_REAL=/src/dist/check/mcsctl \
		$(DEBIAN_IMAGE) sh packaging/scripts_test.sh

# The pictures of the interface that the README and the docs show, in docs/images.
screenshots:
	go test -tags screenshots -count=1 -run '^TestScreenshots$$' ./internal/tui
