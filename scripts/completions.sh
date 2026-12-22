#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# The completions of mcsctl for bash, zsh and fish, in completions/, for the package. They
# ask mcsctl itself what can come next, so they do not change with its commands.
set -eu
mkdir -p completions
CGO_ENABLED=0 go build -o completions/mcsctl ./cmd/mcsctl
for shell in bash zsh fish; do
	completions/mcsctl completion "$shell" >"completions/mcsctl.$shell"
done
rm completions/mcsctl
