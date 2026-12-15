#!/bin/sh
# The end to end test, for make e2e. The test removes its container and its image itself;
# this removes them too if the test is interrupted or runs out of time, which skips that.
# Only what has the label of the test is touched.
set -u

clean() {
	ids=$(docker ps --all --quiet --filter label=mcsctl-e2e)
	[ -z "$ids" ] || docker rm --force --volumes $ids >/dev/null
	ids=$(docker images --quiet --filter label=mcsctl-e2e)
	[ -z "$ids" ] || docker image rm --force $ids >/dev/null
}
trap clean EXIT
trap 'exit 130' INT TERM

go test -tags e2e -count=1 -v -timeout 40m ./test/e2e
