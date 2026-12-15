#!/bin/sh
# Before the package is removed or replaced by another version.
set -e

case $1 in
remove)
	# Minecraft saves the world when it is told to stop.
	if [ -d /run/systemd/system ]; then
		systemctl disable --now mcsctl || true
	else
		systemctl disable mcsctl || true
	fi
	# For postinst, if the package comes back before a purge. The service owns the
	# folder, and systemd gives it to minecraft when it starts.
	[ -d /var/lib/mcsctl ] || mkdir -m 0750 /var/lib/mcsctl
	touch /var/lib/mcsctl/removed
	;;
upgrade)
	# Nothing stops: the new mcsctl takes over. A copy of the unit tells it whether the
	# unit has changed, which only a restart applies.
	if [ -d /var/lib/mcsctl ] && [ -f /usr/lib/systemd/system/mcsctl.service ]; then
		cp /usr/lib/systemd/system/mcsctl.service /var/lib/mcsctl/unit.previous
	fi
	;;
esac
exit 0
