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
# the tests that pass and of the modules that are downloaded. A test that hangs panics
# after the timeout, with what every goroutine was doing.
report() {
	{ "$@" 2>&1; echo "exit status $?" >"$out.code"; } | tee "$out" |
		grep --line-buffered -vE '^ *(=== (RUN|PAUSE|CONT|NAME)|--- PASS)|^PASS$|no test files|^go: downloading '
	grep -qx 'exit status 0' "$out.code"
}
timeout=10m

# How close the tests came to the limits of make test-linux.
peak() { cat "/sys/fs/cgroup/$1" 2>/dev/null || echo unknown; }
limits() { echo "== at most $(peak memory.peak) bytes of memory and $(peak pids.peak) tasks"; }

# A test that hangs panics after the timeout, but not if go test itself cannot run, as
# when it is stopped or the container is out of memory. Then this shows every process,
# the limits and the stacks of the tests, well before the limit of the job, and ends
# what was running then, except this script, which goes on. It runs as root in a
# session of its own: no test reaches it with a signal to its group or, as tester, to
# all.
deadline=1200 # seconds
watchdog() {
	sleep $deadline
	echo "== still running after $deadline seconds: PID, state, process group, command"
	hung=
	for p in /proc/[0-9]*; do
		set -- $(cat "$p/stat" 2>/dev/null)
		[ $# -gt 4 ] && echo "$1 $3 $5 $(tr '\0' ' ' <"$p/cmdline" 2>/dev/null)"
		case ${p#/proc/} in 1 | $$ | $script) ;; *) hung="$hung ${p#/proc/}" ;; esac
	done
	echo "== memory events: $(tr '\n' ' ' </sys/fs/cgroup/memory.events 2>/dev/null)"
	limits
	# The tests show their stacks with SIGQUIT, also those that were stopped, once
	# they go on. By their command: without SYS_PTRACE, /proc/PID/exe of another
	# user cannot be read.
	for p in /proc/[0-9]*; do
		case $(tr '\0' '\n' <"$p/cmdline" 2>/dev/null | head -n 1) in *.test) kill -QUIT "${p#/proc/}" ;; esac
	done
	kill -CONT -1
	sleep 60 # for go test to show the stacks
	echo "== the watchdog ends what is left of the tests"
	kill -KILL $hung 2>/dev/null # not what began since, like the part as root
}
if [ "${1-}" = watchdog ]; then
	script=$2
	watchdog
	exit
fi
setsid sh "$0" watchdog $$ &
watcher=$!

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

# The report generator must get the least priority also when the service has more than
# usual, which only root can give, with SYS_NICE.
echo "== as root, with a niceness of -10"
report nice -n -10 env GOMODCACHE=/home/tester/mod \
	go test -v -timeout $timeout -run '^TestGenerateCancelled$' ./internal/complete || failed=1
if ! grep -qE '^--- PASS: TestGenerateCancelled ' "$out"; then
	echo "TestGenerateCancelled did not pass with a niceness of -10"
	failed=1
fi

limits
kill $watcher 2>/dev/null # unless it has ended
exit $failed
