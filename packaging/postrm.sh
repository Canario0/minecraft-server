#!/bin/sh
# After the package is removed. Not even purge deletes the server, the world, the backups
# or the user minecraft: only the settings of mcsctl and what it keeps for itself.

data=/var/lib/mcsctl # with the server in minecraft and the backups in backups
set -e

# mcsctl is gone by now, so this one text is here, in its two languages, chosen as mcsctl
# does: ui.language in the settings, or else the first of LC_ALL, LC_MESSAGES and LANG.
lang=$(sed -n "/^\[ui\]/,/^\[/s/^[[:space:]]*language[[:space:]]*=[[:space:]]*[\"']\([a-z]*\)[\"'].*/\1/p" /etc/mcsctl/config.toml 2>/dev/null | head -n 1)
case $lang in
en | es) ;;
*)
	lang=en
	for v in "${LC_ALL:-}" "${LC_MESSAGES:-}" "${LANG:-}"; do
		if [ -n "$v" ]; then
			case $v in [Ee][Ss]*) lang=es ;; esac
			break
		fi
	done
	;;
esac

# say ENGLISH SPANISH
say() {
	if [ "$lang" = es ]; then
		printf '%s\n' "$2"
	else
		printf '%s\n' "$1"
	fi
}

# backups says where they are: the folder in the settings, if they say it, between
# double or single quotes.
backups() {
	dir=$(sed -n "/^\[backups\]/,/^\[/s/^[[:space:]]*dir[[:space:]]*=[[:space:]]*[\"']\([^\"']*\)[\"'].*/\1/p" /etc/mcsctl/config.toml 2>/dev/null | head -n 1)
	echo "${dir:-$data/backups}"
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
	rm -rf /etc/mcsctl /var/lib/mcsctl-package
	# Only what the service makes for itself, by name: anything else may be a world or a
	# backup, like a minecraft.old that somebody kept. rm does not follow the links that
	# the service may have left.
	others=
	if [ -d $data ] && [ ! -L $data ]; then
		rm -rf "$data/state.json" "$data/state.json.bad" "$data/lock" "$data/completion" "$data/config.last.toml"
		find $data -mindepth 1 -maxdepth 1 \( -name '.state.json.tmp-*' -o -name '.config.last.toml.tmp-*' \) -exec rm -rf {} +
		rmdir $data 2>/dev/null || true # empty
		others=$(find $data -mindepth 1 -maxdepth 1 ! -name minecraft ! -name backups -printf '%f ' 2>/dev/null | sed 's/ $//')
	fi
	say "The server and its world are still in $data/minecraft, and the backups in $where. The user minecraft is still there too." \
		"El servidor y su mundo siguen en $data/minecraft, y los backups en $where. El usuario minecraft también sigue."
	if [ -n "$others" ]; then
		say "Also kept in $data: $others" "También se conserva en $data: $others"
	fi
fi
exit 0
