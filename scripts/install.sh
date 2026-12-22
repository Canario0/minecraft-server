#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Installs the last release of mcsctl, or updates to it, on Debian and Ubuntu:
#
#	curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
set -eu

fail() {
	echo "install.sh: $*" >&2
	exit 1
}

# The whole script is read before anything runs, so a download that is cut does nothing.
main() {
	url=${MCSCTL_URL:-https://github.com/Canario0/minecraft-server/releases/latest/download}

	for c in apt-get dpkg curl sha256sum; do
		command -v "$c" >/dev/null || fail "it needs $c. mcsctl has packages for Debian and Ubuntu only."
	done
	arch=$(dpkg --print-architecture)
	case $arch in
	amd64 | arm64) ;;
	*) fail "there is no package for $arch, only for amd64 and arm64." ;;
	esac
	sudo=
	if [ "$(id -u)" -ne 0 ]; then
		command -v sudo >/dev/null || fail "run it as root, or install sudo."
		sudo=sudo
	fi

	dir=$(mktemp -d)
	trap 'rm -rf "$dir"' EXIT
	trap 'exit 130' INT TERM
	chmod 755 "$dir" # the user _apt reads the package
	cd "$dir"

	curl -fsSL --retry 3 -o checksums.txt "$url/checksums.txt" || fail "cannot download the list of the last release."
	grep -E "^[0-9a-f]{64}  mcsctl_[0-9A-Za-z.~+-]+_linux_$arch\.deb\$" checksums.txt >package.sum ||
		fail "the last release has no package for $arch."
	[ "$(wc -l <package.sum)" -eq 1 ] || fail "the last release has more than one package for $arch."
	deb=$(cut -c 67- package.sum)
	echo "Downloading $deb"
	curl -fsSL --retry 3 -o "$deb" "$url/$deb" || fail "cannot download $deb."
	sha256sum -c --status package.sum || fail "$deb is not the file of the release: its checksum is another."

	# -y: with curl | sh, the input of apt-get is this script and not the keyboard.
	$sudo apt-get install -y "./$deb" </dev/null
}

main "$@"
