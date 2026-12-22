#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# licenses/copyright, for the package: the license of mcsctl, and those of Go and of each
# module that the binaries contain, whose texts have to go with them.
set -eu
mkdir -p licenses
out=licenses/copyright

modules() {
	for arch in amd64 arm64; do
		CGO_ENABLED=0 GOOS=linux GOARCH=$arch go list -deps \
			-f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/mcsctl
	done
}

# section NAME FILE...
section() {
	printf '\n%s\n%s\n\n' "----------------------------------------------------------------" "$1"
	shift
	cat "$@"
}

goroot=$(go env GOROOT)
golicense=$goroot/LICENSE
[ -f "$golicense" ] || golicense=$goroot/../LICENSE # as Homebrew installs it

modules >licenses/modules
sort -u licenses/modules | sed '/^$/d' >licenses/sorted
{
	cat <<EOF
mcsctl, https://github.com/Canario0/minecraft-server
License: GNU General Public License, version 3 only.
On Debian and Ubuntu its text is in /usr/share/common-licenses/GPL-3.

mcsctl contains the software below, each under its own license.
EOF
	section "Go $(go env GOVERSION)" "$golicense"
	while read -r path version dir; do
		set --
		for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
			[ ! -f "$f" ] || set -- "$@" "$f"
		done
		[ $# -gt 0 ] || {
			echo "licenses.sh: $path has no license file" >&2
			exit 1
		}
		section "$path $version" "$@"
	done <licenses/sorted
} >"$out.new"
mv "$out.new" "$out"
rm licenses/modules licenses/sorted
