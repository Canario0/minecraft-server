#!/bin/sh
# All the tests in a container, for make test-linux. They run as a normal user, because the
# service refuses root, and those that end in _AsRoot as root. A test that is skipped,
# in either part, makes this fail, so that it cannot pass for one that went well.
set -u

# Skipped on purpose: the helper of another test, those of the other account, and the one
# that needs a real server jar.
allowed='TestBaselineVictim|TestGenerate|[A-Za-z]*_AsRoot'
out=/tmp/test-output

# report COMMAND... runs go test -v and shows its output as it comes, without the lines of
# the tests that pass. A test that hangs panics after the timeout, with what every
# goroutine was doing.
report() {
	{ "$@" 2>&1; echo "exit status $?" >"$out.code"; } | tee "$out" |
		grep --line-buffered -vE '^ *(=== (RUN|PAUSE|CONT|NAME)|--- PASS)|no test files'
	grep -qx 'exit status 0' "$out.code"
}
timeout=10m

useradd --create-home tester || exit 1
export GOFLAGS=-buildvcs=false # the folder belongs to somebody else
export MCSCTL_LONG_TESTS=1     # the tests that take a sample go through all of it
failed=0

echo "== as $(id -un tester)"
report setpriv --reuid tester --regid tester --init-groups \
	env HOME=/home/tester GOCACHE=/home/tester/cache GOMODCACHE=/home/tester/mod go test -v -timeout $timeout ./... || failed=1
skipped=$(grep -E '^ *--- SKIP' "$out" | grep -vE "SKIP: ($allowed) ")
if [ -n "$skipped" ]; then
	echo "These tests were skipped, so nobody knows whether they work:"
	echo "$skipped"
	failed=1
fi

echo "== as root"
report env GOMODCACHE=/home/tester/mod \
	go test -v -timeout $timeout -run '_AsRoot$' $(grep -rl '_AsRoot(' --include='*_test.go' internal | xargs -n1 dirname | sort -u | sed 's|^|./|') || failed=1
if ! grep -qE '^--- PASS: .*_AsRoot ' "$out"; then
	echo "No test ran as root"
	failed=1
fi
skipped=$(grep -E '^ *--- SKIP' "$out")
if [ -n "$skipped" ]; then
	echo "These tests were skipped as root, so nobody knows whether they work:"
	echo "$skipped"
	failed=1
fi
exit $failed
