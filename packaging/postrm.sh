#!/bin/sh
# After the package is removed. Not even purge deletes the server, the world, the backups
# or the user minecraft: only the settings of mcsctl and what it keeps for itself.
set -e

lang=en
for v in "${LC_ALL:-}" "${LC_MESSAGES:-}" "${LANG:-}"; do
	if [ -n "$v" ]; then
		case $v in [Ee][Ss]*) lang=es ;; esac
		break
	fi
done

# say ENGLISH SPANISH
say() {
	if [ "$lang" = es ]; then
		printf '%s\n' "$2"
	else
		printf '%s\n' "$1"
	fi
}

# backups says where they are: the folder in the settings, if they say it.
backups() {
	dir=$(sed -n '/^\[backups\]/,/^\[/s/^[[:space:]]*dir[[:space:]]*=[[:space:]]*"\([^"]*\)".*/\1/p' /etc/mcsctl/config.toml 2>/dev/null | head -n 1)
	echo "${dir:-/opt/minecraft-backups}"
}

case $1 in
remove | purge)
	if [ -d /run/systemd/system ]; then
		systemctl daemon-reload || true
	fi
	;;
esac
if [ "$1" = purge ]; then
	where=$(backups)
	rm -rf /etc/mcsctl /var/lib/mcsctl
	say "The server and its world are still in /opt/minecraft, and the backups in $where. The user minecraft is still there too." \
		"El servidor y su mundo siguen en /opt/minecraft, y los backups en $where. El usuario minecraft también sigue."
fi
exit 0
