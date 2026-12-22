#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# make fuzz: each fuzz test for FUZZTIME, one after the other, as go test takes only one.
# An input that fails is left in testdata/fuzz of its package, and printed.
set -u

failed=
found=
for file in $(grep -rl '^func Fuzz' --include='*_test.go' internal); do
	dir=$(dirname "$file")
	for name in $(sed -n 's/^func \(Fuzz[A-Za-z0-9_]*\)(.*/\1/p' "$file"); do
		found=1
		echo "== $dir $name"
		if ! go test "./$dir" -run '^$' -fuzz "^$name\$" -fuzztime "${FUZZTIME:-20s}" -fuzzminimizetime 5s; then
			failed="$failed $name"
			for input in $(git ls-files --others --exclude-standard "$dir/testdata/fuzz/$name"); do
				echo "$input:"
				cat "$input"
			done
		fi
	done
done
[ -n "$found" ] || { echo "there are no fuzz tests" >&2; exit 1; }
[ -z "$failed" ] || { echo "failed:$failed" >&2; exit 1; }
