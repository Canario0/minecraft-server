#!/bin/sh
# SPDX-License-Identifier: GPL-3.0-only
#
# After the package is removed. Not even purge deletes the server, the world, the backups
# or the user minecraft: only the settings of mcsctl and what it keeps for itself.

data=/var/lib/mcsctl # with the server in minecraft and the backups in backups
set -e

# The settings, read once. The service, and so Minecraft and its mods, can write in
# /etc/mcsctl, so config.toml is read only if it is a regular file and not a link, in
# 5 s at most: it could become a named pipe or a link to /dev/zero meanwhile. As the
# service does, a file over 32 KiB (config.MaxFile) is ignored, as if there were none.
conf=/etc/mcsctl/config.toml
settings=
if [ -f $conf ] && [ ! -L $conf ]; then
	settings=$({ timeout 5 head -c 32769 $conf 2>/dev/null || true; echo x; })
	settings=${settings%x}
	if [ "$(printf %s "$settings" | wc -c)" -gt 32768 ]; then
		settings=
	fi
fi

# setting TABLE KEY prints the value of a text setting, in double or single quotes, in
# its table or as a dotted key before the first table.
setting() {
	printf '%s\n' "$settings" | sed -n \
		-e "0,/^\[/s/^[[:space:]]*$1\.$2[[:space:]]*=[[:space:]]*[\"']\([^\"']*\)[\"'].*/\1/p" \
		-e "/^\[$1\]/,/^\[/s/^[[:space:]]*$2[[:space:]]*=[[:space:]]*[\"']\([^\"']*\)[\"'].*/\1/p" |
		head -n 1
}

# mcsctl is gone by now, so this one text is here, in its two languages, chosen as mcsctl
# does: ui.language in the settings, or else the first of LC_ALL, LC_MESSAGES and LANG.
lang=$(setting ui language)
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

# printable prints its argument without control characters, those of C1 in UTF-8 too, one
# by one, because what is around one can join into another:
# the names of the files and the settings come from the user minecraft, and what goes to
# the terminal of root must not control it.
printable() {
	printf '%s' "$1" | LC_ALL=C tr -d '\000-\037\177' | LC_ALL=C sed ':a;s/\xc2[\x80-\x9f]//;ta'
}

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
	dir=$(setting backups dir)
	echo "${dir:-$data/backups}"
}

case $1 in
remove | purge)
	if [ -d /run/systemd/system ]; then
		systemctl daemon-reload || true
	fi
	;;
esac
# The true whitelist is aside during maintenance. The file is only named, never read, and
# nothing is said if a link leads to it.
saved=$data/minecraft/.mcsctl/maintenance.json
if [ "$1" = remove ] && [ ! -L "${saved%/*}" ] && [ ! -L $saved ] && [ -f $saved ]; then
	say "The server is in maintenance: only administrators can get in. The true whitelist is in $saved" \
		"El servidor está en mantenimiento: solo pueden entrar los administradores. La whitelist de verdad está en $saved"
fi
if [ "$1" = purge ]; then
	where=$(printable "$(backups)")
	rm -rf /etc/mcsctl /var/lib/mcsctl-package
	# Only what the service makes for itself, by name: anything else may be a world or a
	# backup, like a minecraft.old that somebody kept. rm does not follow the links that
	# the service may have left.
	others=
	if [ -d $data ] && [ ! -L $data ]; then
		rm -rf "$data/state.json" "$data/state.json.bad" "$data/lock" "$data/completion" "$data/config.last.toml"
		find $data -mindepth 1 -maxdepth 1 \( -name '.state.json.tmp-*' -o -name '.config.last.toml.tmp-*' \) -exec rm -rf {} +
		rmdir $data 2>/dev/null || true # empty
		others=$(printable "$(find $data -mindepth 1 -maxdepth 1 ! -name minecraft ! -name backups -printf '%f ' 2>/dev/null | sed 's/ $//')")
	fi
	say "The server and its world are still in $data/minecraft, and the backups in $where. The user minecraft is still there too." \
		"El servidor y su mundo siguen en $data/minecraft, y los backups en $where. El usuario minecraft también sigue."
	if [ -n "$others" ]; then
		say "Also kept in $data: $others" "También se conserva en $data: $others"
	fi
fi
exit 0
