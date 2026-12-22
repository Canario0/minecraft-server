#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# After the package is unpacked: the user minecraft, its folders and the service. On an
# upgrade the service hands over to the new mcsctl, and Minecraft goes on.
set -e

unit=/usr/lib/systemd/system/mcsctl.service
# What the scripts keep for themselves, only root's: the service's own /var/lib/mcsctl
# belongs to minecraft, and so to whatever runs as it.
state=/var/lib/mcsctl-package
previous=$state/unit.previous # of the old package, kept by its prerm
removed=$state/removed        # the package was removed, and its settings stayed

# note NAME [VALUE] prints a text of mcsctl, in the language of the person.
note() { /usr/bin/mcsctl package-note "$@" || true; }

systemd_runs() { [ -d /run/systemd/system ]; }

# systemctl_or_say ARGS... runs systemctl, and only says so if it does not work, as in a
# chroot.
systemctl_or_say() {
	systemctl "$@" || note systemd_failed "$*"
}

created=
account() {
	getent passwd minecraft >/dev/null && return
	if getent group minecraft >/dev/null; then
		useradd --system --gid minecraft --home-dir /nonexistent --shell /usr/sbin/nologin minecraft
	else
		useradd --system --user-group --home-dir /nonexistent --shell /usr/sbin/nologin minecraft
	fi
	created=1
}

# folder OWNER GROUP MODE PATH makes it, unless there is something there already: then it
# is left as it is.
folder() {
	[ -e "$4" ] || [ -L "$4" ] || install -d -o "$1" -g "$2" -m "$3" "$4"
}

welcome() {
	java=$(java -version 2>&1 | sed -n 's/.* version "\([0-9]*\).*/\1/p' | head -n 1)
	[ -z "$java" ] || note java "$java"
	if [ -n "$created" ]; then
		note user_created
	else
		note user_existed
	fi
	echo
	note permission
	# Without sg, mcsctl cannot use the group before the next login.
	command -v sg >/dev/null 2>&1 || note relogin
	echo
	note next
}

start() {
	if ! systemd_runs; then
		systemctl_or_say enable mcsctl
	elif ! systemctl enable --now mcsctl; then
		note not_started
	fi
}

# taken VERSION waits for the service to run that mcsctl: 60 tries, a probe of at most
# 5 s and a pause of 1 s each. It counts tries, not the clock, which can step back.
taken() {
	i=0
	while [ "$i" -lt 60 ]; do
		if timeout 5 /usr/bin/mcsctl status --json 2>/dev/null | grep -qF "\"version\": \"$1\""; then
			return 0
		fi
		sleep 1
		i=$((i + 1))
	done
	return 1
}

# upgrade hands the service over to the new mcsctl. Never a stop or a restart: those stop
# Minecraft for everyone who plays.
upgrade() {
	changed=
	if [ -f "$previous" ] && ! cmp -s "$previous" "$unit"; then
		changed=1
	fi
	rm -f "$previous"
	if ! systemd_runs || ! systemctl is-active --quiet mcsctl; then
		return # it will start with everything new
	fi
	version=$(/usr/bin/mcsctl --version)
	version=${version#mcsctl }
	if ! systemctl reload mcsctl; then
		note reload_failed "$version"
	elif taken "$version"; then
		note taken "$version"
	else
		note not_taken "$version"
	fi
	if [ -n "$changed" ]; then
		note unit_changed
	fi
}

# undo_remove puts the service back as it was before a prerm remove that failed.
undo_remove() {
	if [ -e "$state/was-enabled" ]; then
		systemctl_or_say enable mcsctl
	fi
	if [ -e "$state/was-active" ] && systemd_runs; then
		systemctl start mcsctl || note not_started
	fi
	rm -f "$removed" "$state/was-enabled" "$state/was-active"
}

case $1 in
configure)
	account
	# The server and its backups are in /var/lib/mcsctl, which systemd makes for the
	# service, and the service makes the rest.
	folder root minecraft 2770 /etc/mcsctl # empty: the setup writes config.toml
	if systemd_runs; then
		systemctl_or_say daemon-reload
	fi
	if [ -z "${2:-}" ] || [ -e "$removed" ]; then
		rm -f "$removed" "$state/was-enabled" "$state/was-active"
		start
		welcome
	else
		upgrade
	fi
	;;
abort-remove)
	undo_remove
	;;
abort-upgrade)
	rm -f "$previous" # nothing was stopped
	;;
esac
exit 0
