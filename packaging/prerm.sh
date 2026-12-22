#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# Before the package is removed or replaced by another version.
set -e

# What the scripts keep for themselves. Only root can write in /var/lib, so nobody else
# can put a file or a link there; /var/lib/mcsctl belongs to minecraft.
state=/var/lib/mcsctl-package

keep() {
	if [ -L "$state" ] || { [ -e "$state" ] && [ ! -d "$state" ]; }; then
		rm -f "$state"
	fi
	install -d -o root -g root -m 0755 "$state"
}

case $1 in
remove)
	keep
	rm -f "$state/was-enabled" "$state/was-active"
	if systemctl is-enabled --quiet mcsctl 2>/dev/null; then
		: >"$state/was-enabled"
	fi
	if systemctl is-active --quiet mcsctl 2>/dev/null; then
		: >"$state/was-active"
	fi
	# For postinst, if the package comes back before a purge.
	: >"$state/removed"
	# Minecraft saves the world when it is told to stop.
	if [ -d /run/systemd/system ]; then
		systemctl disable --now mcsctl || true
	else
		systemctl disable mcsctl || true
	fi
	;;
upgrade)
	# Nothing stops: the new mcsctl takes over. A copy of the unit tells it whether the
	# unit has changed, which only a restart applies.
	if [ -f /usr/lib/systemd/system/mcsctl.service ]; then
		keep
		cp --remove-destination /usr/lib/systemd/system/mcsctl.service "$state/unit.previous"
	fi
	;;
esac
exit 0
