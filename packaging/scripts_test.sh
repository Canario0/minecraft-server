#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# The maintainer scripts of the package, for make deb-check. It runs as root in a throwaway
# Debian container without systemd: systemctl, java and sleep are fakes that write down
# what they are asked and answer as the test says. mcsctl is a fake too, except for the
# texts, which the real one at $MCSCTL_REAL prints.
set -u

dir=$(cd "$(dirname "$0")" && pwd)
t=/tmp/check
unit=/usr/lib/systemd/system/mcsctl.service
state=/var/lib/mcsctl-package
failed=0

fail() {
	printf 'FAIL: %s\n' "$*"
	failed=1
}

# has FILE PATTERN, lacks FILE PATTERN: whether an extended regular expression matches.
has() { grep -qE -- "$2" "$1" || fail "$1 does not have /$2/:$(printf '\n'; cat "$1")"; }
lacks() { ! grep -qE -- "$2" "$1" || fail "$1 has /$2/:$(printf '\n'; cat "$1")"; }

# owned PATH 'OWNER:GROUP MODE'
owned() {
	got=$(stat -c '%U:%G %a' "$1" 2>&1)
	[ "$got" = "$2" ] || fail "$1 is $got, want $2"
}

# run NAME SCRIPT ARGS... runs a maintainer script with a clean log of systemctl. What it
# prints is in $t/NAME.out, and it has to succeed, within a minute: a script that hangs
# would hang apt.
run() {
	name=$1 script=$2
	shift 2
	: >"$t/systemctl.log"
	: >"$t/sleeps"
	if ! timeout 60 sh "$dir/$script" "$@" >"$t/$name.out" 2>&1; then
		fail "$script $* failed or did not end:$(printf '\n'; cat "$t/$name.out")"
	fi
}

# Nothing that stops Minecraft: neither stop, restart, kill nor --now.
never_stops() { lacks "$t/systemctl.log" '(^| )(stop|restart|try-restart|reload-or-restart|try-reload-or-restart|kill|isolate)( |$)|--now'; }

fake() {
	cat >"$1"
	chmod 755 "$1"
}

setup() {
	[ -x "${MCSCTL_REAL:-}" ] || {
		echo "MCSCTL_REAL must be a mcsctl built for this machine"
		exit 1
	}
	export DEBIAN_FRONTEND=noninteractive
	if ! { apt-get update -qq >/dev/null && apt-get install -y -qq shellcheck >/dev/null; }; then
		echo "cannot install shellcheck"
		exit 1
	fi
	# The service would have made /var/lib/mcsctl.
	mkdir -p $t /run/systemd/system "$(dirname $unit)" /var/lib/mcsctl
	cp "$dir/mcsctl.service" $unit
	fake /usr/local/bin/systemctl <<-EOF
		#!/bin/sh
		echo "\$*" >>$t/systemctl.log
		case "\$*" in
		"is-active --quiet mcsctl") [ -e $t/active ] ;;
		"is-enabled --quiet mcsctl") [ -e $t/enabled ] ;;
		"reload mcsctl") [ ! -e $t/takes-over ] || cp $t/new-version $t/running-version ;;
		daemon-reload) [ ! -e $t/broken ] ;;
		enable*) [ ! -e $t/broken ] && touch $t/enabled ;;
		disable*) rm -f $t/enabled ;;
		esac
	EOF
	# The status of an unconfigured server ends in 3, and game_version is a trap.
	fake /usr/bin/mcsctl <<-EOF
		#!/bin/sh
		case "\$1" in
		--version) echo "mcsctl \$(cat $t/new-version)" ;;
		status)
			[ "\$2" = --json ] || exit 2
			printf '{\n  "phase": "stopped",\n  "game_version": "%s",\n  "version": "%s"\n}\n' "\$(cat $t/new-version)" "\$(cat $t/running-version)"
			exit 3
			;;
		package-note) exec "$MCSCTL_REAL" "\$@" ;;
		*) exit 2 ;;
		esac
	EOF
	fake /usr/local/bin/sleep <<-EOF
		#!/bin/sh
		echo "\$*" >>$t/sleeps
	EOF
	fake /usr/local/bin/java <<-'EOF'
		#!/bin/sh
		echo 'openjdk version "25.0.1" 2025-10-21' >&2
		echo 'OpenJDK Runtime Environment (build 25.0.1+8-Debian-1)' >&2
	EOF
	fake /usr/local/bin/sg <<-'EOF'
		#!/bin/sh
		exit 1
	EOF
	echo 0.2.0 >$t/new-version
	echo 0.1.0 >$t/running-version
}

check_shellcheck() {
	echo "== shellcheck"
	shellcheck "$dir/postinst.sh" "$dir/prerm.sh" "$dir/postrm.sh" "$dir/scripts_test.sh" || fail "shellcheck"
}

check_new_install() {
	echo "== a new install"
	run new postinst.sh configure ""
	id=$(getent passwd minecraft)
	case $id in
	minecraft:x:*:*::/nonexistent:/usr/sbin/nologin) ;;
	*) fail "user minecraft: $id" ;;
	esac
	[ "$(id -u minecraft)" -lt 1000 ] || fail "minecraft is not a system user"
	[ "$(id -gn minecraft)" = minecraft ] || fail "the group of minecraft is $(id -gn minecraft)"
	[ "$(id -Gn minecraft)" = minecraft ] || fail "minecraft is in $(id -Gn minecraft)"
	[ ! -e /opt/minecraft ] || fail "it made /opt/minecraft"
	[ ! -e /opt/minecraft-backups ] || fail "it made /opt/minecraft-backups"
	owned /etc/mcsctl 'root:minecraft 2770'
	[ -z "$(ls -A /etc/mcsctl)" ] || fail "/etc/mcsctl is not empty"
	has $t/systemctl.log '^daemon-reload$'
	has $t/systemctl.log '^enable --now mcsctl$'
	lacks $t/systemctl.log 'restart|reload mcsctl|stop'
	has $t/new.out 'Java 25'
	has $t/new.out 'minecraft created, without root access'
	# shellcheck disable=SC2016 # $USER is for the person to expand
	has $t/new.out '^  sudo usermod -aG minecraft \$USER$'
	lacks $t/new.out 'log out'
	has $t/new.out 'type mcsctl to create your server'
	[ "$(id -Gn root)" = root ] || fail "root joined $(id -Gn root)"

	echo "== again, in Spanish and without sg, with the folders already there"
	chmod 2750 /etc/mcsctl
	echo 'x = 1' >/etc/mcsctl/config.toml
	chmod 0644 /etc/mcsctl/config.toml
	rm /usr/local/bin/sg
	mv /usr/bin/sg /usr/bin/sg.away
	LANG=es_ES.UTF-8
	export LANG
	run again postinst.sh configure ""
	mv /usr/bin/sg.away /usr/bin/sg
	owned /etc/mcsctl 'root:minecraft 2750'
	chmod 2770 /etc/mcsctl
	owned /etc/mcsctl/config.toml 'root:minecraft 644'
	[ "$(getent passwd | grep -c '^minecraft:')" = 1 ] || fail "two users minecraft"
	has $t/again.out 'Usuario minecraft'
	# shellcheck disable=SC2016
	has $t/again.out 'sudo usermod -aG minecraft \$USER'
	has $t/again.out 'cierra la sesión'
	has $t/again.out 'escribe mcsctl para crear tu servidor'
	lacks $t/again.out 'created'
	LC_ALL=C
	export LC_ALL
	run english postinst.sh configure ""
	unset LANG LC_ALL
	has $t/english.out 'type mcsctl'

	echo "== the language in the settings beats the locale"
	printf '[ui]\nlanguage = "es"\n' >/etc/mcsctl/config.toml
	LC_ALL=C
	export LC_ALL
	run settings postinst.sh configure ""
	unset LC_ALL
	has $t/settings.out 'escribe mcsctl para crear tu servidor'
	echo 'x = 1' >/etc/mcsctl/config.toml
}

check_without_systemd() {
	echo "== a new install where systemd does not run"
	rmdir /run/systemd/system
	run nosystemd postinst.sh configure ""
	mkdir /run/systemd/system
	has $t/systemctl.log '^enable mcsctl$'
	lacks $t/systemctl.log 'daemon-reload|--now|reload|restart|stop'

	echo "== a systemctl that does not work does not stop the install"
	touch $t/broken
	rmdir /run/systemd/system
	run offline postinst.sh configure ""
	mkdir /run/systemd/system
	has $t/offline.out 'systemctl enable mcsctl did not work'
	run nobus postinst.sh configure ""
	rm $t/broken
	has $t/nobus.out 'systemctl daemon-reload did not work'
	has $t/nobus.out 'journalctl -u mcsctl'
	has $t/nobus.out 'type mcsctl'
}

# What runs as minecraft can write in /var/lib/mcsctl. Nothing that it puts there makes
# root write elsewhere, enable the service or say that the unit has changed.
check_planted() {
	echo "== links and files planted in /var/lib/mcsctl"
	chown minecraft:minecraft /var/lib/mcsctl
	echo victim >$t/victim
	for f in unit.previous was-enabled was-active; do
		ln -sfn $t/victim /var/lib/mcsctl/$f
	done
	ln -sfn $t/created-by-root /var/lib/mcsctl/removed
	touch $t/active $t/enabled $t/takes-over
	run planted-prerm prerm.sh upgrade 0.2.0
	run planted-up postinst.sh configure 0.1.0
	run planted-remove prerm.sh remove
	[ "$(cat $t/victim)" = victim ] || fail "root wrote through a link: $(cat $t/victim)"
	[ ! -e $t/created-by-root ] || fail "root made a file through a link"
	rm -f $state/removed $state/was-enabled $state/was-active /var/lib/mcsctl/*

	echo "== a planted removed and unit copy"
	touch $t/active $t/enabled
	: >/var/lib/mcsctl/removed
	echo '[Service]' >/var/lib/mcsctl/unit.previous
	systemctl disable mcsctl
	run fake-removed postinst.sh configure 0.1.0
	lacks $t/systemctl.log 'enable'
	lacks $t/fake-removed.out 'unit|usermod'
	rm -f /var/lib/mcsctl/*
}

check_abort() {
	echo "== a remove that fails puts the service back"
	touch $t/active $t/enabled
	run abort-prerm prerm.sh remove
	run abort postinst.sh abort-remove 0.2.0
	has $t/systemctl.log '^enable mcsctl$'
	has $t/systemctl.log '^start mcsctl$'
	[ ! -e $state/removed ] || fail "abort-remove left it removed"

	echo "== a disabled service stays so, running if it ran"
	touch $t/active
	rm -f $t/enabled
	run abort-prerm prerm.sh remove
	rm $t/active
	run abort-off postinst.sh abort-remove 0.2.0
	lacks $t/systemctl.log 'enable'
	has $t/systemctl.log '^start mcsctl$'

	echo "== a disabled and stopped service stays so"
	run abort-prerm prerm.sh remove
	run abort-none postinst.sh abort-remove 0.2.0
	lacks $t/systemctl.log 'enable|start'

	echo "== a failed upgrade stops nothing"
	touch $t/active $t/enabled
	run abort-prerm prerm.sh upgrade 0.2.0
	run abort-up postinst.sh abort-upgrade 0.2.0
	never_stops
	lacks $t/systemctl.log 'disable'
	[ ! -e $state/unit.previous ] || fail "abort-upgrade left the copy"
	rm -f $state/removed
}

check_upgrade() {
	echo "== an upgrade that takes over"
	touch $t/active $t/takes-over
	run prerm prerm.sh upgrade 0.2.0
	lacks $t/systemctl.log '.'
	cmp -s $unit $state/unit.previous || fail "prerm upgrade did not keep the unit"
	owned $state 'root:root 755'
	run up postinst.sh configure 0.1.0
	has $t/systemctl.log '^daemon-reload$'
	has $t/systemctl.log '^reload mcsctl$'
	never_stops
	lacks $t/systemctl.log 'enable'
	has $t/up.out '0\.2\.0'
	lacks $t/up.out 'unit|usermod'
	[ ! -e $state/unit.previous ] || fail "the copy of the unit was left"

	echo "== an upgrade with another unit"
	echo 0.1.0 >$t/running-version
	run prerm prerm.sh upgrade 0.2.0
	echo '# changed' >>$unit
	run unit postinst.sh configure 0.1.0
	cp "$dir/mcsctl.service" $unit
	has $t/systemctl.log '^reload mcsctl$'
	never_stops
	has $t/unit.out 'sudo systemctl restart mcsctl'

	echo "== an upgrade that does not take over within 60 s"
	echo 0.1.0 >$t/running-version
	rm $t/takes-over
	run late postinst.sh configure 0.1.0
	never_stops
	[ "$(wc -l <$t/sleeps)" -ge 60 ] || fail "it waited $(wc -l <$t/sleeps) times"
	has $t/late.out 'mcsctl status'

	echo "== an upgrade with the service stopped"
	rm $t/active
	run stopped postinst.sh configure 0.1.0
	lacks $t/systemctl.log 'reload mcsctl|enable|restart|stop'
	[ ! -s $t/sleeps ] || fail "it waited for a stopped service"
}

check_remove() {
	echo "== remove, and install again"
	touch $t/active
	run remove prerm.sh remove
	has $t/systemctl.log '^disable --now mcsctl$'
	run postrm postrm.sh remove
	if [ ! -d /etc/mcsctl ] || [ ! -d /var/lib/mcsctl ]; then
		fail "remove deleted the settings"
	fi
	lacks $t/systemctl.log 'stop|restart'
	rm $t/active
	# The settings stay, so dpkg says which version they were of.
	run reinstall postinst.sh configure 0.1.0
	has $t/systemctl.log '^enable --now mcsctl$'
	has $t/reinstall.out 'usermod'
	[ ! -e $state/removed ] || fail "it still looks removed"
	run up postinst.sh configure 0.1.0
	lacks $t/systemctl.log 'enable'
}

# Removing during maintenance says where the true whitelist is, and does not read it.
check_remove_maintenance() {
	echo "== remove during maintenance"
	own=/var/lib/mcsctl/minecraft/.mcsctl
	file=$own/maintenance.json
	rm -rf /var/lib/mcsctl/minecraft $t/elsewhere
	run none postrm.sh remove
	lacks $t/none.out 'maintenance'
	mkdir -p $own $t/elsewhere
	echo secret-whitelist | tee $file >$t/elsewhere/maintenance.json
	LANG='' LC_ALL='' LC_MESSAGES='' run english postrm.sh remove
	has $t/english.out "in maintenance: only administrators can get in. The true whitelist is in $file"
	lacks $t/english.out 'secret'
	LANG=es_ES.UTF-8 LC_ALL='' LC_MESSAGES='' run spanish postrm.sh remove
	has $t/spanish.out "en mantenimiento: solo pueden entrar los administradores. La whitelist de verdad está en $file"
	lacks $t/spanish.out 'secret'

	for planted in file folder pipe; do
		rm -rf $own
		case $planted in
		file) mkdir $own && ln -s $t/elsewhere/maintenance.json $file ;;
		folder) ln -s $t/elsewhere $own ;;
		pipe) mkdir $own && mkfifo $file ;;
		esac
		run "planted-$planted" postrm.sh remove
		lacks "$t/planted-$planted.out" 'maintenance|secret'
	done
	rm -rf /var/lib/mcsctl/minecraft $t/elsewhere
}

check_purge() {
	echo "== purge"
	mkdir -p /var/lib/mcsctl/minecraft/world /var/lib/mcsctl/backups /var/lib/mcsctl/completion
	echo level >/var/lib/mcsctl/minecraft/world/level.dat
	echo backup >/var/lib/mcsctl/backups/x.tar.gz
	echo '{}' >/var/lib/mcsctl/state.json
	echo '{}' >/var/lib/mcsctl/completion/26.3.json
	mkdir -p /var/lib/mcsctl/minecraft.old/world /var/lib/mcsctl/minecraft.written-after-removal-20261215-101010/world
	echo level >/var/lib/mcsctl/minecraft.old/world/level.dat
	echo level >/var/lib/mcsctl/minecraft.written-after-removal-20261215-101010/world/level.dat
	echo notes >/var/lib/mcsctl/notes.txt
	echo x >/var/lib/mcsctl/config.last.toml
	echo x >/var/lib/mcsctl/.state.json.tmp-123
	echo victim >$t/victim
	ln -sfn $t/victim /var/lib/mcsctl/lock
	printf "[server]\\ndir = '/srv/no'\\n\\n[backups]\\nevery = '24h'\\ndir = '/srv/backups'\\n\\n[ui]\\nlanguage = 'es'\\n" >/etc/mcsctl/config.toml
	run elsewhere postrm.sh purge
	has $t/elsewhere.out '/srv/backups'
	has $t/elsewhere.out 'siguen en'
	lacks $t/elsewhere.out '/srv/no|/var/lib/mcsctl/backups'
	for f in state.json lock completion config.last.toml .state.json.tmp-123; do
		if [ -e /var/lib/mcsctl/$f ] || [ -L /var/lib/mcsctl/$f ]; then fail "purge left /var/lib/mcsctl/$f"; fi
	done
	mkdir -p /etc/mcsctl
	run purge postrm.sh purge
	[ -f /var/lib/mcsctl/minecraft/world/level.dat ] || fail "purge deleted the world"
	[ -f /var/lib/mcsctl/backups/x.tar.gz ] || fail "purge deleted the backups"
	left=$(echo /var/lib/mcsctl/* /var/lib/mcsctl/.[!.]*)
	[ "$left" = "/var/lib/mcsctl/backups /var/lib/mcsctl/minecraft /var/lib/mcsctl/minecraft.old /var/lib/mcsctl/minecraft.written-after-removal-20261215-101010 /var/lib/mcsctl/notes.txt /var/lib/mcsctl/.[!.]*" ] ||
		fail "purge left $left"
	[ -f /var/lib/mcsctl/minecraft.old/world/level.dat ] || fail "purge deleted minecraft.old"
	has $t/purge.out 'Also kept in /var/lib/mcsctl: .*minecraft\.old'
	has $t/purge.out 'notes\.txt'
	rm -rf /var/lib/mcsctl/minecraft.old /var/lib/mcsctl/minecraft.written-after-removal-* /var/lib/mcsctl/notes.txt
	[ "$(cat $t/victim)" = victim ] || fail "purge removed through a link"
	[ ! -e /etc/mcsctl ] || fail "purge left /etc/mcsctl"
	[ ! -e $state ] || fail "purge left $state"
	getent passwd minecraft >/dev/null || fail "purge deleted the user"
	getent group minecraft >/dev/null || fail "purge deleted the group"
	has $t/purge.out '/var/lib/mcsctl/minecraft\b'
	has $t/purge.out '/var/lib/mcsctl/backups'
	rm -rf /var/lib/mcsctl
	mkdir -p /var/lib/mcsctl /etc/mcsctl
	echo '{}' >/var/lib/mcsctl/state.json
	run empty postrm.sh purge
	[ ! -e /var/lib/mcsctl ] || fail "purge left /var/lib/mcsctl without a server"
	lacks $t/systemctl.log 'stop|restart'
}

# The service, and so Minecraft and its mods, can write in /etc/mcsctl: config.toml may
# be a named pipe, which would make root wait for ever, or a link to /dev/zero, which
# never ends, or a link to a file that is not the settings. Purge reads none of them,
# and keeps the server and the backups all the same.
check_purge_hostile() {
	echo "== purge with a config.toml that is not a regular file"
	printf '[ui]\nlanguage = "es"\n\n[backups]\ndir = "/srv/linked"\n' >$t/linked.toml
	for kind in fifo zero linked; do
		rm -rf /var/lib/mcsctl /etc/mcsctl
		mkdir -p /var/lib/mcsctl/minecraft/world /var/lib/mcsctl/backups /var/lib/mcsctl/minecraft.old /etc/mcsctl
		echo level >/var/lib/mcsctl/minecraft/world/level.dat
		echo backup >/var/lib/mcsctl/backups/x.tar.gz
		echo level >/var/lib/mcsctl/minecraft.old/level.dat
		echo '{}' >/var/lib/mcsctl/state.json
		case $kind in
		fifo) mkfifo /etc/mcsctl/config.toml ;;
		zero) ln -s /dev/zero /etc/mcsctl/config.toml ;;
		linked) ln -s $t/linked.toml /etc/mcsctl/config.toml ;;
		esac
		LANG='' LC_ALL='' LC_MESSAGES='' run "hostile-$kind" postrm.sh purge
		has "$t/hostile-$kind.out" 'The server and its world are still in /var/lib/mcsctl/minecraft, and the backups in /var/lib/mcsctl/backups\.'
		lacks "$t/hostile-$kind.out" '/srv/linked'
		[ -f /var/lib/mcsctl/minecraft/world/level.dat ] || fail "$kind: purge deleted the world"
		[ -f /var/lib/mcsctl/backups/x.tar.gz ] || fail "$kind: purge deleted the backups"
		[ -f /var/lib/mcsctl/minecraft.old/level.dat ] || fail "$kind: purge deleted minecraft.old"
		[ ! -e /var/lib/mcsctl/state.json ] || fail "$kind: purge left state.json"
		if [ -e /etc/mcsctl ] || [ -L /etc/mcsctl ]; then fail "$kind: purge left /etc/mcsctl"; fi
	done
	[ "$(cat $t/linked.toml)" != "" ] || fail "purge emptied the file that the link named"

	echo "== purge with names that hold escape sequences"
	rm -rf /var/lib/mcsctl
	mkdir -p /var/lib/mcsctl/minecraft /etc/mcsctl
	esc=$(printf '\033')
	csi=$(printf '\302\233') # the C1 one, in UTF-8
	touch "/var/lib/mcsctl/evil${esc}]0;owned$(printf '\007')name" "/var/lib/mcsctl/apc${esc}_x${esc}\\name" \
		"/var/lib/mcsctl/c1${csi}[2Jname" "/var/lib/mcsctl/two$(printf '\302\302\233\233')[2Jname" "/var/lib/mcsctl/caf$(printf '\303\251')name" \
		"/var/lib/mcsctl/bare$(printf '\233')[2Jname"
	printf '[backups]\ndir = "/srv/%s[2Jbackups"\n' "$esc" >/etc/mcsctl/config.toml
	LANG='' LC_ALL='' LC_MESSAGES='' run escapes postrm.sh purge
	if [ -n "$(LC_ALL=C tr -d '\n\040-\176' <$t/escapes.out)" ]; then
		fail "purge printed a control character:$(printf '\n'; od -c $t/escapes.out)"
	fi
	has $t/escapes.out 'Also kept in /var/lib/mcsctl: .*evil\?\]0;owned\?name'
	has $t/escapes.out 'apc\?_x\?\\name'
	has $t/escapes.out 'c1\?\?\[2Jname'
	has $t/escapes.out 'two\?\?\?\?\[2Jname'
	has $t/escapes.out 'caf\?\?name'
	has $t/escapes.out 'bare\?\[2Jname'
	has $t/escapes.out 'the backups in /srv/\?\[2Jbackups\.'
	[ "$(find /var/lib/mcsctl -maxdepth 1 -name '*name' | wc -l)" = 6 ] || fail "purge removed the files with those names"

	echo "== purge with many long names"
	(cd /var/lib/mcsctl && seq 5000 | sed "s/$/$(printf 'a%.0s' $(seq 130))$(printf '\302\200%.0s' $(seq 60))/" | xargs touch)
	run many postrm.sh purge
	has $t/many.out 'Also kept in /var/lib/mcsctl: .*\.\.\.$'
	[ "$(wc -c <$t/many.out)" -lt 5000 ] || fail "purge printed all the names"

	echo "== purge with dotted keys"
	rm -rf /var/lib/mcsctl
	mkdir -p /var/lib/mcsctl/minecraft /etc/mcsctl
	printf 'ui.language = "es"\nbackups.dir = "/srv/dotted"\n\n[server]\nmemory = "2G"\n' >/etc/mcsctl/config.toml
	LANG='' LC_ALL='' LC_MESSAGES='' run dotted postrm.sh purge
	has $t/dotted.out 'siguen en /var/lib/mcsctl/minecraft, y los backups en /srv/dotted\.'
	rm -rf /var/lib/mcsctl
}

setup
check_shellcheck
check_new_install
check_without_systemd
check_upgrade
check_planted
check_abort
check_remove
check_remove_maintenance
check_purge
check_purge_hostile
if [ $failed = 0 ]; then
	echo PASS
fi
exit $failed
