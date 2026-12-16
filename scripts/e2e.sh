#!/bin/sh
# The end to end tests: make e2e runs lifecycle, and make e2e-package runs package. The
# tests remove their containers and images themselves; this removes them too if a test is
# interrupted or runs out of time, which skips that. Only what has the label of this run
# is touched, not that of other runs.
set -u

MCSCTL_E2E_RUN=$(date +%s)-$$
export MCSCTL_E2E_RUN

debs=
made_dist= # dist/ was not there, and the packages of this run made it
made_completions= # the same for completions/, which make deb writes for the package
clean() {
	ids=$(docker ps --all --quiet --filter "label=mcsctl-e2e=$MCSCTL_E2E_RUN")
	[ -z "$ids" ] || docker rm --force --volumes $ids >/dev/null
	ids=$(docker images --quiet --filter "label=mcsctl-e2e=$MCSCTL_E2E_RUN")
	[ -z "$ids" ] || docker image rm --force $ids >/dev/null
	[ -z "$debs" ] || rm -rf "$debs"
	# make deb writes dist/ from a container, as root where Docker runs as root.
	for made in ${made_dist:+dist} ${made_completions:+completions}; do
		if ! rm -rf "$made" 2>/dev/null; then
			docker run --rm --label "mcsctl-e2e=$MCSCTL_E2E_RUN" -v "$PWD":/src --entrypoint rm "$GORELEASER_IMAGE" -rf "/src/$made"
		fi
	done
}
trap clean EXIT
trap 'exit 130' INT TERM

case ${1:-} in
lifecycle)
	# LOADER=fabric, paper or vanilla runs only that one.
	case ${LOADER:-} in
	"" | fabric | paper | vanilla) ;;
	*)
		echo "LOADER must be fabric, paper or vanilla, not $LOADER" >&2
		exit 2
		;;
	esac
	go test -tags e2e -count=1 -v -timeout 60m -run "^TestLifecycle\$${LOADER:+/^$LOADER\$}" ./test/e2e
	;;
package)
	# Four versions of the package, one after the other, for the machine of Docker.
	if [ -z "${GORELEASER_IMAGE:-}" ]; then
		echo "run it with make e2e-package" >&2
		exit 2
	fi
	arch=$(docker version --format '{{.Server.Arch}}') || exit 1
	debs=$(mktemp -d) || exit 1
	[ -e dist ] || made_dist=1
	[ -e completions ] || made_completions=1
	for i in 1 2 3 4; do
		if ! GORELEASER_CURRENT_TAG=v0.2.$i make deb >"$debs/build.log" 2>&1; then
			cat "$debs/build.log"
			exit 1
		fi
		cp dist/mcsctl_0.2."$i"-*_linux_"$arch".deb "$debs/$i.deb" || exit 1
	done
	MCSCTL_E2E_DEBS=$debs go test -tags e2e -count=1 -v -timeout 60m -run '^TestPackage$' ./test/e2e
	;;
*)
	echo "usage: $0 lifecycle|package" >&2
	exit 2
	;;
esac
