# minecraft-server

Install and run a Fabric Minecraft Java server on Debian or Ubuntu with systemd, plus two
small console tools.

## Install

```bash
git clone <this repo> && cd minecraft-server
sudo ./install.sh --accept-eula
```

| Option | Default |
|---|---|
| `--version V` | Newest stable game version that Fabric and every mod support |
| `--heap SIZE` | Total RAM minus 2 GB (at least `1G`) |
| `--mods "a b c"` | `fabric-api lithium ferrite-core easyauth skinrestorer essential-commands` (Modrinth slugs) |
| `--no-defaults` | Skip the baseline settings below |

The script installs the Java version the game needs, creates a `minecraft` user, downloads
the Fabric launcher and the mods (each checked against its Modrinth SHA-512), installs the
units and the CLI, starts the server once to generate its configs, then applies:

- `server.properties`: whitelist on and enforced, no RCON or query, online players hidden
  from the server list, `op-permission-level=2`.
- EasyAuth: premium players log in automatically; non-premium players need a password
  created by an admin; a non-premium client cannot use a premium player's name.
- Essential Commands: only `/tpa` and its companions are enabled.

It checks every mod before downloading anything, so a mod without a build for the chosen
version stops the install before it changes the system.

## CLI

```bash
mc list                       # send a console command, print its output
mc whitelist add <name>
mc-update check               # show available mod / loader / game updates
mc-update apply               # mods only, with confirmation
mc-update apply --loader      # mods + Fabric loader
mc-update apply --patch       # mods + loader + game patch (e.g. 26.3 -> 26.3.1)
mc-update check 26.4          # can all mods move to 26.4 yet?
```

`mc-update apply` backs up the whole server to `/opt/minecraft-backups` (keeps 3), swaps the
files, starts the server and rolls back by itself if it does not reach `Done`. Root only
runs `systemctl` and `journalctl`; downloads and file changes run as `minecraft`.

## systemd

| Unit | What it does |
|---|---|
| `minecraft.service` | Runs the server as `minecraft`, sandboxed (`ProtectSystem=strict`, only `/opt/minecraft` writable) |
| `minecraft.socket` | FIFO at `/run/minecraft.stdin` wired to the server's stdin; `mc` writes to it |
| `minecraft.service.d/console.conf` | Connects the FIFO, sends output to the journal, treats exit 143 (SIGTERM) as a clean stop |

Java heap: `MC_HEAP` in `/etc/default/minecraft` (for example `MC_HEAP=4G`), then
`systemctl restart minecraft`.

Players connect on TCP 25565; open it on your firewall.

## mcsctl (in development)

`mcsctl` is one program that will replace the scripts above: it installs a Fabric, Paper
or Vanilla server, looks after it as a systemd service, and has a terminal interface for
the console, the logs and the settings. It does not handle mods, backups or updates of the
game yet, so the scripts are still the way to run a real server. **Do not use it with a
world that matters until backups exist.**

Versions follow [semantic versioning](https://semver.org): `0.x` while it is in
development, with one minor version for each stage.

### Install

mcsctl comes as a Debian package, for Debian 12 or newer and Ubuntu 24.04 or newer, on
amd64 and arm64. It needs Java 25 or newer. Ubuntu and Debian 13 have it as
`openjdk-25-jre-headless`, which apt installs with the package. Debian 12 does not: add
the repository of [Eclipse Temurin](https://adoptium.net/installation/linux/) first, and
install its Java:

```bash
sudo apt install -y wget apt-transport-https gpg
sudo install -d -m 755 /etc/apt/keyrings
wget -qO - https://packages.adoptium.net/artifactory/api/gpg/key/public | gpg --dearmor | sudo tee /etc/apt/keyrings/adoptium.gpg > /dev/null
echo "deb [signed-by=/etc/apt/keyrings/adoptium.gpg] https://packages.adoptium.net/artifactory/deb $(awk -F= '/^VERSION_CODENAME/{print$2}' /etc/os-release) main" | sudo tee /etc/apt/sources.list.d/adoptium.list
sudo apt update && sudo apt install temurin-25-jdk
```

Then install the package, give yourself permission, and log in again. There are no
releases yet: build the package with `make deb` (see [Build](#build)), which leaves it in
`dist/`.

```bash
sudo apt install ./mcsctl_<version>_linux_<arch>.deb
sudo usermod -aG minecraft $USER
```

The package creates the user `minecraft`, without root access, and starts the service
`mcsctl`. Type `mcsctl` and it opens the onboarding, which creates the server: the type,
the version, the memory and who administers it. Everything it asks for can also be given
to `mcsctl setup` (see [Commands](#commands)).

The server lives in `/var/lib/mcsctl/minecraft` and the backups will go in
`/var/lib/mcsctl/backups`; systemd makes `/var/lib/mcsctl` for the service at every start.
The settings of mcsctl are in `/etc/mcsctl/config.toml`. The package also installs the
completion of `mcsctl` for bash, zsh and fish; bash needs the package `bash-completion`.

People in the `minecraft` group can use every command; right after `usermod -aG minecraft`,
before logging in again, `mcsctl` uses `sg` to get the group by itself.

To update mcsctl, install the newer package the same way. The new version takes over from
the running one and Minecraft goes on: nobody is disconnected. If it cannot take over yet
(Minecraft is starting or stopping), it does so as soon as it can, and `mcsctl status`
says how it goes.

`sudo apt remove mcsctl` stops the service and Minecraft, and keeps everything else.
`sudo apt purge mcsctl` also removes the settings of mcsctl, but never the server, the
world, the backups or the user `minecraft`: to remove those, see
[Start over](#start-over).

### Build

Needs Go (the version in `go.mod`), and Docker for all but the first two:

```bash
make build        # ./mcsctl
make test         # the tests, with the race detector
make test-linux   # the tests in a Linux container, as a normal user and as root
make deb          # the packages for amd64 and arm64, in dist/
make deb-check    # the scripts of the package, in a Debian container
make e2e          # a real server of each type under a real systemd, in a container
make e2e-package  # the package installed, upgraded and purged in Debian and Ubuntu
```

`make e2e` and `make e2e-package` need the network, and accept the Minecraft EULA for the
test servers they create. Their containers and images are removed at the end; Docker's
build cache keeps their layers, so the next run is faster (`docker builder prune` removes
them).

### Start over

To remove the server and its world and set up a new one:

```bash
sudo systemctl stop mcsctl
sudo rm -rf /var/lib/mcsctl/minecraft
sudo systemctl start mcsctl
```

Then `mcsctl` offers the setup again. If the folder is removed while Minecraft runs, the
service makes it again by itself once Minecraft is stopped. Minecraft writes part of its world
back when it stops; the service moves that to
`/var/lib/mcsctl/minecraft.written-after-removal-DATE`, which you can remove. If the whole `/var/lib/mcsctl`
is removed, the service cannot write in it until it starts again: it does so by itself
when Minecraft is not running, and otherwise `mcsctl status` says to run
`sudo systemctl restart mcsctl`.

### Commands

`mcsctl setup` with no options opens the onboarding, as `mcsctl` does when there is no
server. With options it creates the server from the command line. Then it needs
`--accept-eula`: with it you accept the
[Minecraft EULA](https://aka.ms/MinecraftEULA), which every server has to. It also needs
`/var/lib/mcsctl/minecraft` empty, except with `--recover`.

| Option | Default |
|---|---|
| `--loader TYPE` | `fabric`: to add mods. `paper`, to use plugins (only the builds that Paper marks `STABLE`). `vanilla`, the game with nothing added. It cannot change once the world exists |
| `--version V` | the newest Minecraft that the type has, stable unless `--unstable`; any other version it has, too |
| `--memory SIZE` | Java's heap, like `512M` or `6G`: all that the machine or its container has but 2 GB, and at least 1 GB |
| `--admin PLAYER` | nobody: the player who will be an administrator (op) |
| `--no-whitelist` | with a whitelist, enforced: only who is on it can join. Without it, anybody who has the address of the server can |
| `--hardcore` | off: whoever dies can only watch. Minecraft takes it when it creates the world |
| `--unstable` | off: also snapshots, pre-releases and release candidates, and Paper's beta builds |
| `--recover` | off: keep the server that is there, whose settings of mcsctl are missing, and only write them. It takes only `--memory`, and not `--accept-eula`: the server has its EULA already |
| `--accept-eula` | needed to create a server |

```bash
mcsctl setup --accept-eula      # a Fabric server: newest Minecraft, memory from the machine
mcsctl setup --accept-eula --loader paper --version 26.3 --memory 4G --admin Ana
mcsctl status                   # how it is; exit 0 running, 3 not running, 4 failed
mcsctl console                  # the interface, in the Console tab
mcsctl                          # the interface, in the Summary tab
mcsctl logs                     # the last 50 lines of Minecraft's log
mcsctl logs -n 200 -f           # the last 200, then new ones until Ctrl+C
mcsctl logs --level warn --grep joined
mcsctl cmd "whitelist add Ana"  # send a command and print what Minecraft says right after
mcsctl config get               # the settings, with their keys; see Settings
mcsctl config set max-players 10
mcsctl config edit              # config.toml in your editor; --properties for server.properties
mcsctl backup create            # a permanent backup now; --temp for one that mcsctl deletes by itself
mcsctl backup list              # a page at a time; --json for one line each
mcsctl backup keep ID           # make a temporary backup permanent
mcsctl backup delete ID         # asks first; --yes to skip it
mcsctl backup restore ID        # a backup of how it is now goes first; another game version needs it typed (--confirm VERSION)
mcsctl backup free              # delete the old temporary backups that make room, after showing them; --yes to skip the question
mcsctl delete-server            # after a permanent backup; asks you to type confirm (--confirm confirm)
mcsctl start
mcsctl stop                     # warns the players, saves the world and stops
mcsctl restart
```

`stop` and `restart`: if somebody is playing, they are told in the game and have 10 seconds
(`server.warn_players`). During that countdown Ctrl+C cancels it; after it, Ctrl+C only
leaves and the stop goes on. `--now` does not wait (the players are still told). After a
`stop`, Minecraft stays stopped until somebody starts it or the machine boots again, even if
the service restarts. If it was already stopped, `stop` says so and succeeds.

`stop --force` ends Minecraft at once **without saving the world**: whatever happened since
the last save is lost. It always asks first, unless you add `--yes`, and at the end says
whether Minecraft was forced, had already stopped by itself, or that it is not known yet
(then see `mcsctl status`). Try a normal `stop` first.

### The interface

Every screen has the tabs at the top, the content in the middle and, when it needs them,
a row of buttons at the bottom. The keys are the same everywhere; the full list is in
[docs/tui-controls.md](docs/tui-controls.md).

| Key | What it does |
|---|---|
| ↑ / ↓ | move inside the content and never reach a button; past the first or the last, they scroll the rest |
| ← / → | change the value with the focus; in the tabs, a row of buttons or a pop-up, choose |
| Space | mark a box, or choose an option |
| Enter | act: press, edit, mark a box, choose and go on |
| Tab / Shift+Tab | to the next zone / the one before; from anywhere Shift+Tab reaches the tabs |
| 1, 2, 3 | open a tab, unless something is being written |
| Esc | one step back; the bar says which. It never changes the tab, quits or discards |
| PgUp / PgDn | move the focus a page; past the first or the last, or where nothing has the focus, they scroll |
| Ctrl+S, or the state at the right of the tabs | the server menu |
| Ctrl+T | free the mouse, to select text as in any terminal, and take it again |
| Ctrl+Z | suspend, as in any terminal program |
| Ctrl+C | quit (it asks first if the settings have changes not saved) |

The bar at the bottom names first the key for what has the focus, and last how to quit. A
pop-up takes only its own keys, Ctrl+C too, until it is answered; a click does what the
focus and Enter would. Red is for what acts on the server: stop, restart and force.
On a Mac it names the keys as a Mac keyboard has them: PgUp is Fn+↑, Home is Fn+←, End is Fn+→.

In the onboarding the versions are one list, the newest first under the name of each
series, with the newest stable one chosen. ↓ and PgDn go on into the older ones, which
are asked for as they come near; Home and End go to the newest and the oldest. Nothing is
written: `mcsctl setup --version` takes any version.

The Console is a shell: Tab completes a command and its arguments, as the installed game
allows: values such as `creative`, ids such as `minecraft:diamond` (with or without
`minecraft:`), and the players of the whitelist, those who have played, and the selectors
`@p @a @r @s` (and `@e @n` where any entity goes). Again for the next candidate, Esc to
undo, Enter to keep it; the next Enter sends the line. Where nothing completes what goes there, such as coordinates, Tab
says what it is (`<x> <y> <z>`) and writes nothing. ↑ and ↓ bring back the commands
sent before, and digits are text. Shift+Tab leaves it for the tabs, and the bar always says
so. Its log scrolls
with PgUp / PgDn (on a Mac, Fn+↑ / Fn+↓), Shift+↑ / Shift+↓, and Ctrl+End (Ctrl+Fn+→) goes
back to the newest lines. Ctrl+F filters the log and Ctrl+L chooses the level.

To copy, drag over the text, or double click for a word and triple click for a line. If the
terminal does not let programs copy, press Ctrl+T and select as usual, or hold Shift (most
terminals), Option (iTerm2) or Fn (Apple's Terminal) while you select. Inside tmux, add
`set -g set-clipboard on` to `~/.tmux.conf`. In GNU screen with flow control on, Ctrl+S does
not reach the program: click the state, or run `screen -X flow off`. With `NO_COLOR` set
there are no colours.

Tab knows the commands of the installed Minecraft version, which the service learns from
Minecraft itself a few seconds after it first starts with that version. That uses up to
about 1 GB of memory for those seconds, so with less free it waits for a later start. It
learns them from the game as Mojang makes it, so it does not know the commands that mods
or plugins add: those can still be typed and sent.

A stop from the interface asks first, says who will be disconnected, and can be cancelled
during the countdown. If Minecraft does not stop, it offers to force it.

In the Settings tab a change is not saved at once: it is marked with ●, and while there
is one the foot of the box counts them and has two buttons, Save and Discard. Tab goes
from any setting to Save, Tab again to Discard; Shift+Tab goes back; ← and → choose too;
Enter presses the button, and Esc goes back to the setting. A setting of text takes what
is typed as soon as it has the focus; Esc undoes it, and ↑ ↓ or Tab leave it in the draft. The arrows ↑ ↓ never reach
them, and PgUp / PgDn page through the settings. Ctrl+O saves from anywhere in the tab, and Ctrl+E opens server.properties in the
editor. Save writes all of it, or nothing if a value is not valid or a file has changed
meanwhile. Leaving the tab, the server menu and quitting ask first. `mcsctl config set`
and `config edit` save at once.

### Settings

The Settings tab and `mcsctl config` show and change the same settings: those of mcsctl, in
`/etc/mcsctl/config.toml`, and the usual ones of Minecraft, in `server.properties`. In the
tab a change is a draft until it is saved (see above); `config set` and `config edit`
save at once. Those marked *restart* apply when Minecraft starts again (`mcsctl restart`),
and until then the tab and `config get` say so. What changes outside mcsctl, from the game
as with `/whitelist on` or by hand in a file, is kept too, and the tab says who changed it.

| Key | In the tab | Default | Values | |
|---|---|---|---|---|
| `server.memory` | Memory | the machine or its container, minus 2 GB, at least 1 GB | like `512M` or `6G`, at most what the machine has | restart |
| `server.stop_timeout` | Time to stop before offering to force | `1m` | how long `stop` waits before it says so and offers to force it; at most `1h` | |
| `server.warn_players` | Warn players before a stop | `10s` | `0s` does not warn | |
| `max-players` | Max players | `20` | 1 to 1000 | restart |
| `white-list` | Invite only (whitelist) | `true` after `setup` unless `--no-whitelist`. In a server.properties without the line, the tab shows `false`, but Minecraft takes the default of its version, `true` from 26.4, and writes it at its next start | `true` or `false` | restart |
| `motd` | Server list message | `A Minecraft Server` | one line, at most 120 characters | restart |
| `difficulty` | Difficulty | `easy` | `peaceful`, `easy`, `normal`, `hard` | restart |
| `gamemode` | Game mode | `survival` | `survival`, `creative`, `adventure`, `spectator` | restart |
| `server-port` | Port | `25565` | 1024 to 65535 | restart |
| `online-mode` | Check accounts with Mojang (online-mode) | `true` | `true` or `false`: without it, anyone can join with someone else's name | restart |
| `view-distance` | View distance (chunks) | `10` | 3 to 32 | restart |
| `simulation-distance` | Simulation distance (chunks) | `10` | 3 to 32 | restart |
| `ui.language` | Language | `auto` | `auto`, `en`, `es` | |
| `ui.mouse` | Mouse | `true` | `true` or `false` | |

`config.toml` is read again when it changes.

Nothing is forced by itself. When the service itself stops (`systemctl stop`, shutting the
machine down), it gives Minecraft at least 5 minutes to save the world, or `stop_timeout`
if that is longer, and tells systemd to wait for it.

Minecraft keeps its logs in `/var/lib/mcsctl/minecraft/logs`, with up to 7 old ones per day.

### Updating mcsctl without the package

The package does this by itself. With a program of your own, put it next to the old one
and rename it over it, so that the running one is never half written, then tell the
service:

```bash
sudo install -m 755 ./mcsctl /usr/bin/mcsctl.new
sudo mv /usr/bin/mcsctl.new /usr/bin/mcsctl
sudo systemctl reload mcsctl
```

The new version takes over from the running one, and Minecraft goes on: nobody is
disconnected. If the new version cannot take over, the old one keeps running and
`mcsctl status` says why.

### Trying it on macOS

The service also runs on macOS, in a terminal, for development. Point it at folders of your
own with these variables, and use the same ones for every command:

```bash
export MCSCTL_SERVER_DIR=~/mc/server MCSCTL_CONFIG=~/mc/config.toml \
       MCSCTL_STATE_DIR=~/mc/state MCSCTL_SOCKET=~/mc/mcsctl.sock
mkdir -p ~/mc/state
./mcsctl serve &                         # needs the Java version the game asks for
./mcsctl setup --accept-eula --memory 2G
./mcsctl
kill %1                                  # ends the service; Minecraft saves and stops
```

## License

[GNU General Public License, version 3](LICENSE).
