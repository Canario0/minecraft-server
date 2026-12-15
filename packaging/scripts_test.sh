#!/bin/sh
# The maintainer scripts of the package, for make deb-check. It runs as root in a throwaway
# Debian container without systemd: systemctl, mcsctl, java and sleep are fakes that write
# down what they are asked and answer as the test says.
set -u

dir=$(cd "$(dirname "$0")" && pwd)
t=/tmp/check
unit=/usr/lib/systemd/system/mcsctl.service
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
# prints is in $t/NAME.out, and it has to succeed.
run() {
	name=$1 script=$2
	shift 2
	: >"$t/systemctl.log"
	: >"$t/sleeps"
	if ! sh "$dir/$script" "$@" >"$t/$name.out" 2>&1; then
		fail "$script $* failed:$(printf '\n'; cat "$t/$name.out")"
	fi
}

# Nothing that stops Minecraft: neither stop, restart, kill nor --now.
never_stops() { lacks "$t/systemctl.log" '(^| )(stop|restart|try-restart|reload-or-restart|try-reload-or-restart|kill|isolate)( |$)|--now'; }

fake() {
	cat >"$1"
	chmod 755 "$1"
}

setup() {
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
		"reload mcsctl") [ ! -e $t/takes-over ] || cp $t/new-version $t/running-version ;;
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
	owned /opt/minecraft 'minecraft:minecraft 750'
	owned /opt/minecraft-backups 'minecraft:minecraft 750'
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
	chmod 0755 /opt/minecraft-backups
	echo 'x = 1' >/etc/mcsctl/config.toml
	chmod 0644 /etc/mcsctl/config.toml
	rm /usr/local/bin/sg
	mv /usr/bin/sg /usr/bin/sg.away
	LANG=es_ES.UTF-8
	export LANG
	run again postinst.sh configure ""
	mv /usr/bin/sg.away /usr/bin/sg
	owned /opt/minecraft-backups 'minecraft:minecraft 755'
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
}

check_without_systemd() {
	echo "== a new install where systemd does not run"
	rmdir /run/systemd/system
	run nosystemd postinst.sh configure ""
	mkdir /run/systemd/system
	has $t/systemctl.log '^enable mcsctl$'
	lacks $t/systemctl.log 'daemon-reload|--now|reload|restart|stop'
}

check_upgrade() {
	echo "== an upgrade that takes over"
	touch $t/active $t/takes-over
	run prerm prerm.sh upgrade 0.2.0
	lacks $t/systemctl.log '.'
	cmp -s $unit /var/lib/mcsctl/unit.previous || fail "prerm upgrade did not keep the unit"
	run up postinst.sh configure 0.1.0
	has $t/systemctl.log '^daemon-reload$'
	has $t/systemctl.log '^reload mcsctl$'
	never_stops
	lacks $t/systemctl.log 'enable'
	has $t/up.out '0\.2\.0'
	lacks $t/up.out 'unit|usermod'
	[ ! -e /var/lib/mcsctl/unit.previous ] || fail "the copy of the unit was left"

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
	[ ! -e /var/lib/mcsctl/removed ] || fail "it still looks removed"
	run up postinst.sh configure 0.1.0
	lacks $t/systemctl.log 'enable'
}

check_purge() {
	echo "== purge"
	mkdir -p /opt/minecraft/world /var/lib/mcsctl
	echo level >/opt/minecraft/world/level.dat
	echo backup >/opt/minecraft-backups/x.tar.gz
	echo '{}' >/var/lib/mcsctl/state.json
	printf '[server]\ndir = "/srv/no"\n\n[backups]\nevery = "24h"\ndir = "/srv/backups"\n' >/etc/mcsctl/config.toml
	run elsewhere postrm.sh purge
	has $t/elsewhere.out '/srv/backups'
	lacks $t/elsewhere.out '/srv/no|/opt/minecraft-backups'
	mkdir -p /etc/mcsctl
	run purge postrm.sh purge
	[ -f /opt/minecraft/world/level.dat ] || fail "purge deleted the world"
	[ -f /opt/minecraft-backups/x.tar.gz ] || fail "purge deleted the backups"
	[ ! -e /etc/mcsctl ] || fail "purge left /etc/mcsctl"
	[ ! -e /var/lib/mcsctl ] || fail "purge left /var/lib/mcsctl"
	getent passwd minecraft >/dev/null || fail "purge deleted the user"
	getent group minecraft >/dev/null || fail "purge deleted the group"
	owned /opt/minecraft 'minecraft:minecraft 750'
	has $t/purge.out '/opt/minecraft\b'
	has $t/purge.out '/opt/minecraft-backups'
	lacks $t/systemctl.log 'stop|restart'
}

setup
check_shellcheck
check_new_install
check_without_systemd
check_upgrade
check_remove
check_purge
if [ $failed = 0 ]; then
	echo PASS
fi
exit $failed
