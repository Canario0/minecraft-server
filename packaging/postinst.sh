#!/bin/sh
# After the package is unpacked: the user minecraft, its folders and the service. On an
# upgrade the service hands over to the new mcsctl, and Minecraft goes on.
set -e

unit=/usr/lib/systemd/system/mcsctl.service
previous=/var/lib/mcsctl/unit.previous # of the old package, kept by its prerm
removed=/var/lib/mcsctl/removed        # the package was removed, and its settings stayed

# As in mcsctl: the first of LC_ALL, LC_MESSAGES and LANG that is set says the language.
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

systemd_runs() { [ -d /run/systemd/system ]; }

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
	[ -z "$java" ] || echo "✓ Java $java"
	if [ -n "$created" ]; then
		say "✓ User minecraft created, without root access" "✓ Usuario minecraft creado, sin acceso root"
	else
		say "✓ User minecraft, which already existed" "✓ Usuario minecraft, que ya existía"
	fi
	echo
	say "To use mcsctl without sudo, give yourself permission:" "Para usar mcsctl sin sudo, date permiso:"
	echo "  sudo usermod -aG minecraft \$USER"
	# Without sg, mcsctl cannot use the group before the next login.
	command -v sg >/dev/null 2>&1 || say "After that, log out and log in again." "Luego cierra la sesión y vuelve a entrar."
	echo
	say "Then type mcsctl to create your server." "Después escribe mcsctl para crear tu servidor."
}

start() {
	if ! systemd_runs; then
		systemctl enable mcsctl
	elif ! systemctl enable --now mcsctl; then
		say "The service did not start. See why with: journalctl -u mcsctl" "El servicio no ha arrancado. Mira por qué con: journalctl -u mcsctl"
	fi
}

# taken VERSION waits up to 60 s for the service to run that mcsctl.
taken() {
	end=$(($(date +%s) + 60))
	i=0
	while [ "$i" -lt 60 ] && [ "$(date +%s)" -lt "$end" ]; do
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
		say "The service could not be asked to use mcsctl $version. Try again with: sudo systemctl reload mcsctl" \
			"No se ha podido pedir al servicio que use mcsctl $version. Prueba otra vez con: sudo systemctl reload mcsctl"
	elif taken "$version"; then
		say "mcsctl $version is running, and Minecraft did not stop." "mcsctl $version está en marcha, y Minecraft no se ha parado."
	else
		say "The service does not use mcsctl $version yet: it will once Minecraft finishes starting or stopping, or the operation in progress ends. See how it goes with: mcsctl status" \
			"El servicio aún no usa mcsctl $version: lo hará cuando Minecraft termine de arrancar o de pararse, o cuando acabe la operación en curso. Mira cómo va con: mcsctl status"
	fi
	if [ -n "$changed" ]; then
		say "The systemd unit has changed. That part applies at the next sudo systemctl restart mcsctl, which also restarts Minecraft." \
			"La unidad de systemd ha cambiado. Esa parte se aplica en el próximo sudo systemctl restart mcsctl, que también reinicia Minecraft."
	fi
}

case $1 in
configure)
	account
	folder minecraft minecraft 0750 /opt/minecraft
	folder minecraft minecraft 0750 /opt/minecraft-backups
	folder root minecraft 2770 /etc/mcsctl # empty: the setup writes config.toml
	if systemd_runs; then
		systemctl daemon-reload
	fi
	if [ -z "${2:-}" ] || [ -e "$removed" ]; then
		rm -f "$removed"
		start
		welcome
	else
		upgrade
	fi
	;;
esac
exit 0
