# mcsctl

Install, run and look after a Minecraft Java server (Fabric, Paper or Vanilla) on Debian
or Ubuntu with systemd, from the command line or a terminal interface.

## mcsctl (in development)

`mcsctl` is one program that installs a Fabric, Paper or Vanilla server, looks after it as
a systemd service, makes and restores backups of it, and has a terminal interface for the
console, the logs, the backups and the settings. It looks for updates of the mods and the
loader, and applies them. It turns mods on and off, deletes and updates them, with a way
back; it does not install new ones yet.

Versions follow [semantic versioning](https://semver.org): `0.x` while it is in
development, with one minor version for each stage.

### Install

mcsctl comes as a Debian package, for Debian 13 or newer and Ubuntu 24.04 or newer, on
amd64 and arm64. It needs Java 25 or newer; if there is none, apt installs
`openjdk-25-jre-headless` with the package.

Install the last release, give yourself permission, and log in again.
[install.sh](scripts/install.sh) downloads the package, checks its checksum and installs it
with apt:

```bash
curl -fsSL https://raw.githubusercontent.com/Canario0/minecraft-server/main/scripts/install.sh | sh
sudo usermod -aG minecraft $USER
```

To do it by hand, download the package for your machine and `checksums.txt` from the
[releases](https://github.com/Canario0/minecraft-server/releases/latest), and:

```bash
sha256sum -c --ignore-missing checksums.txt
sudo apt install ./mcsctl_<version>_linux_<arch>.deb
```

The package creates the user `minecraft`, without root access, and starts the service
`mcsctl`. Type `mcsctl` and it opens the onboarding, which creates the server: the type,
the version, the memory and who administers it. Everything it asks for can also be given
to `mcsctl setup` (see [Commands](#commands)).

The server lives in `/var/lib/mcsctl/minecraft` and the backups go in
`/var/lib/mcsctl/backups`; systemd makes `/var/lib/mcsctl` for the service at every start.
Players connect on TCP 25565; open it on your firewall.
The settings of mcsctl are in `/etc/mcsctl/config.toml`. The package also installs the
completion of `mcsctl` for bash, zsh and fish; bash needs the package `bash-completion`.

People in the `minecraft` group can use every command; right after `usermod -aG minecraft`,
before logging in again, `mcsctl` uses `sg` to get the group by itself.

To update mcsctl, run `install.sh` again, or install the newer package by hand. The new
version takes over from the running one and Minecraft goes on: nobody is disconnected. If
it cannot take over yet (Minecraft is starting or stopping), it does so as soon as it can,
and `mcsctl status` says how it goes.

`sudo apt remove mcsctl` stops the service and Minecraft, and keeps everything else.
`sudo apt purge mcsctl` also removes the settings of mcsctl, but never the server, the
world, the backups or the user `minecraft`: to delete the server, see
[Delete the server](#delete-the-server).

### Build

Needs Go (the version in `go.mod`) and git, and Docker for `test-linux`, `deb-check`,
`e2e` and `e2e-package`:

```bash
make build        # ./mcsctl
make test         # the tests, with the race detector
make fuzz         # new inputs for what reads the files and answers of others
make test-linux   # the tests in a Linux container, as a normal user and as root
make deb          # the packages for amd64 and arm64, in dist/
make deb-check    # the scripts of the package, in a Debian container
make e2e          # a real server of each type under a real systemd, in a container
make e2e-package  # the package installed, upgraded and purged in Debian and Ubuntu
```

`make deb` runs [GoReleaser](https://goreleaser.com) with `go run`. The first time it
downloads and compiles it, which takes about a minute; then Go has it in its cache.

`make e2e` and `make e2e-package` need the network, and accept the Minecraft EULA for the
test servers they create. Their containers and images are removed at the end; Docker's
build cache keeps their layers, so the next run is faster (`docker builder prune` removes
them).

### Backups

A backup is the server folder in a `.tar.gz`, taken while Minecraft runs: the service
turns saving off, saves the world, copies, and turns saving on again. `logs/`,
`crash-reports/` and `.mcsctl/` are left out. Backups are in `/var/lib/mcsctl/backups`,
each one as `ID.tar.gz` with its `ID.json`; the ID is the UTC date and time and five
letters, like `20261216-093000-K3QZP`. A backup is checked after it is written, and
`mcsctl backup list` shows only those that are complete.

| Kind | When | Kept |
|---|---|---|
| `automatic` | every `backups.every` (24h), or `backup create --temp` | the newest `backups.keep` (3), counted together with before-restore and before-change |
| `before-restore` | before a restore, with `--backup-first` | the newest `backups.keep` (3), counted together with automatic and before-change |
| `before-change` | before an update, an upgrade or a change to mods (unless `--no-backup`) | the newest `backups.keep` (3), counted together with automatic and before-restore |
| `manual` | `backup create` | until you delete it |
| `before-delete` | before `delete-server` | until you delete it |

Automatic backups are made only while Minecraft is running, and one when the machine
comes back, not one for each time missed. A failed automatic backup is tried again an hour
later (or after `backups.every`, if that is sooner), never in a loop, and a restore or a
delete is never tried again by itself. `backups.every = "0s"` turns them off: use
`mcsctl backup create --temp` from cron instead. Old temporary backups are deleted after
a backup goes well, never a permanent one, the last valid one or the one being restored,
and none while `config.toml` cannot be read and the defaults are used instead.
`mcsctl backup keep ID` makes a temporary one permanent.

A backup can have a name, of up to 60 characters: `backup create --name`, `backup rename`,
or Rename… in the Backups tab. It is shown with the date and can be changed or taken away at
any time. It is only in `ID.json`: the ID and the files stay the same, the commands take the
ID, and a temporary backup with a name is still deleted by itself.

```bash
mcsctl backup create                  # permanent; --temp for one that mcsctl deletes by itself
mcsctl backup list                    # newest first, a page at a time; --json for scripts
mcsctl backup create --name "Before the wedding"
mcsctl backup rename 20261216-093000-K3QZP "Before the wedding"   # --clear takes the name away
mcsctl backup keep 20261216-093000-K3QZP
mcsctl backup restore 20261216-093000-K3QZP --backup-first
mcsctl backup delete 20261216-093000-K3QZP --yes
```

```cron
0 4 * * * mcsctl backup create --temp --now
```

If somebody is playing, they are told in the game: a backup waits `backups.warn_players`
(30s), a restore or a delete waits `server.warn_players`. Ctrl+C cancels while it waits;
`--now` does not wait. With `stop_server = true`, an automatic backup stops Minecraft
instead, with warnings at 5 minutes, 1 minute and 10 seconds.

Restoring stops Minecraft, puts the backup in place and starts Minecraft again, even if it
was stopped. `logs/`, `crash-reports/` and `.mcsctl/` stay as they are. **What there was
before is lost once the restored server starts**, unless a `before-restore` backup of it is
made first: `--backup-first`, or the box in the interface, which is not marked by default.
If Minecraft does not start after a restore, nothing is undone by itself: what there was
stays set aside, and `mcsctl status` says where, until Minecraft runs or the server is
deleted. If no backup that can be read has it, because none was made or it was deleted
since, a later restore, an update, `upgrade` and `delete-server` name its folder before
they delete it. A backup of another game version or loader changes the game, so it asks
for the version typed: `--confirm VERSION`, or in a terminal; `--yes` is not enough. After
a power cut, the service finishes or cleans up the restore when it starts.

A backup never fills the disk: it needs the size of its file, 64 MiB and a reserve of 5%
of the disk (at least 1 GiB) free in the backups folder. The size of the file is
estimated from how much the last backup compressed, plus 10%; the first one counts the
whole size of the server. If a backup grows past that and reaches the reserve, it stops,
its file is removed, and the next one counts the whole size.

A restore needs the size of what it extracts, and the same margin and reserve, on the
disk of the server; with `--backup-first`, also the room of that backup. An update needs
the same, for putting its backup back if Minecraft does not start. Only that may use the
reserve, down to 64 MiB free.

If there is not enough, nothing starts and the message says how much is missing. If the
backup before an update or a restore comes out larger than estimated and leaves no room
to go on, nothing changes, Minecraft runs again and that backup stays. If deleting old
temporary backups would be enough, the message says so: delete them with
`mcsctl backup delete ID`, or from the panel, which offers them after an automatic backup
had no room. `mcsctl status` says when the last automatic backup failed, and why.

The Backups tab (`4`, `3` with Vanilla) lists them, makes one, and restores, makes permanent
or deletes the one chosen.

#### Another folder for the backups

Set `backups.dir` with `mcsctl config edit` (it is not in the Settings tab). The folder
must exist, and the service must be allowed to write in it, which needs:

```bash
sudo systemctl edit mcsctl
```

```ini
[Service]
ReadWritePaths=-/mnt/backups
```

Then `sudo systemctl restart mcsctl`. The folder must belong to `minecraft` and nobody
else may write in it: `sudo install -d -o minecraft -g minecraft -m 0750 /mnt/backups`.
Each folder above it must belong to root or `minecraft`, and nobody else may write in it
unless it is sticky. What is restored from the folder runs as `minecraft`, so mcsctl uses no
other. Everyone in the `minecraft` group can read the backups, with all that the server has.

The first backup there leaves a `.mcsctl-backups` file. If it is missing later, no backup
is made: the disk may not be mounted, and the backups would fill the main one.

### Updates

```bash
mcsctl updates                  # what the last look found: mods, loader, and if Minecraft has a hotfix
mcsctl updates check            # look now
mcsctl updates apply            # shows what would change, asks, and applies it
```

The service looks for updates by itself (`updates.check_every`). If a `config.toml` from
before has less than `1h` there, `1h` is used and `mcsctl status` says so. Applying them makes a
backup first, stops Minecraft for a moment, replaces the files and starts it; if it does
not start, the backup is put back. `--now` does not wait for the players. `mcsctl status`
says how many updates there are.

What is applied is what you were shown. If it would be something else by then, because a
version was withdrawn or a mod was changed, nothing is touched: the new list is shown and you
are asked again, or, with `--yes` or `--confirm`, it ends with an error. A new version of a
mod whose number is lower than the installed one is marked, and the updates wait for you to
apply them by hand. A mod that you disabled yourself is never enabled.

Only the mods and the loader are updated, by hand or by themselves (`updates.auto_mods`),
never the version of the game. A hotfix, such as 26.4.1 for 26.4, can break mods as any other
version can. So when there is one, `mcsctl updates`, `mcsctl status` and the Updates tab only
say that it is out, and the first and the last also how many of your mods have no version for
it yet. You change to it with `mcsctl upgrade 26.4.1`, or with its button in the tab. The old
`updates.auto_hotfix` is ignored with a warning: delete its line from `config.toml`.

The service does one thing at a time: what is asked for meanwhile is refused, and
it also says around when that should end, when it can tell.

### Mods

| Command | What it does |
|---|---|
| `mcsctl mods` | the mods, enabled or disabled, and the updates found |
| `mcsctl mods enable NAME...` | enables them, and the mods that they need |
| `mcsctl mods disable NAME...` | disables them, and the mods that need them |
| `mcsctl mods remove NAME...` | deletes them, and disables the mods that need them |
| `mcsctl mods update NAME...` | updates them to the newest version for this game |
| `mcsctl mods update NAME --version X` | takes one mod to that version (its number or id), even an older one |
| `mcsctl mods search TEXT... [--page N]` | looks for mods on Modrinth for this game and loader, 20 to a page |
| `mcsctl mods show NAME [--unstable]` | the card of a mod and its versions for this game; betas with `--unstable` |
| `mcsctl mods add NAME\|FILE.jar...` | adds mods from Modrinth with the mods they need, or jars of your own, all with one restart |
| `mcsctl mods check NAME...` | asks Modrinth now for a new version, and what it would bring |

`enable`, `disable`, `remove`, `add` and `update` show what they would do, ask, and apply it
all with one restart, or a start if Minecraft is stopped. `--yes` does not ask, and `--now`
does not wait for the players. `NAME` is the name of the mod, its id or its file, in upper or
lower case; if it could be more than one, nothing is done and they are listed, so use the
file. A jar copied in by hand, even with `sudo`, is listed and changed as any other.

The plan warns of mods that do not go together or lack another ("may" when it cannot be
sure), and of blocks and items that go from the world. A `before-change` backup is made first by
default: if a mod that adds blocks or items goes, Minecraft takes them out of the world, and
only a backup brings them back. `--no-backup` makes none, and then the plan warns, in English
or in Spanish:

> No backup: if something goes wrong, you will not be able to get the world back
>
> Sin backup: si algo sale mal, no podrás recuperar el mundo

If there is room for the change but not for its backup, the message says that `--no-backup`
would fit. If the plan is not what was shown by the time it is applied, it is shown again and
you are asked again; with `--yes`, it ends with an error. Without a terminal and without
`--yes`, it only shows the plan. Disabling a mod that a change of version disabled only keeps
it disabled, with no restart.

If Minecraft does not start with the new mods, it stays stopped with them, and nothing is put
back by itself: neither the mods of before nor the world. The answer, `mcsctl mods` and
`mcsctl status` name the mods that the end of the log blames (`mcsctl logs` shows it), and
give the commands that fix it: `mcsctl mods disable NAME` for each one that is enabled, and
`mcsctl backup restore ID` for the backup made first, while it is there: the backup is the way
back. Removing the mod or changing its version fixes it too. A later `mcsctl start`, or a start
of the machine, runs the mods as they are in the folder; if it fails again, Minecraft stays
stopped again. Once Minecraft runs, the failure is no longer shown. Updates and changes of
version are not like this: if Minecraft does not start after one, their backup is put back by
itself. Paper starts even if a plugin does not load: the change stays, and the answer and
`mcsctl status` name the plugin.

Minecraft is started with `-Duser.language=en -Duser.country=US`, so that the errors of Fabric
are recognised on a system in another language. Where `JDK_JAVA_OPTIONS` or
`JAVA_TOOL_OPTIONS` already set `user.language` or `user.country`, that one is left to them.

A jar is read for its name, version and the mods it needs. If the jars inside it cannot all be
read, `mcsctl mods` says "not read whole" under its row, the panel says so in its actions, and
the plan says that it may have what another mod lacks. Only the first 500 jars of the folder of
mods, by name, are read (`mods.MaxJars`): with more, `mcsctl mods`, the plan and the panel say
that only some of the mods were looked at.

### Players

```bash
mcsctl players                          # the whitelist, the administrators, the banned and who plays; --json
mcsctl players whitelist add Ana Luis   # or Ana,Luis; also whitelist remove
mcsctl players op Ana                   # the level that /op gives; --level 1 to 4 for another
mcsctl players deop Ana
mcsctl players kick Ana --reason "afk"
mcsctl players ban Ana --reason "griefing"
mcsctl players pardon Ana
```

Every change is made at once, or is an error that says who it failed for. `op` gives a new
administrator the level of `/op`, and who already is one keeps theirs. With `--level`, another
level for a new one, or any change for who already is one, needs a restart of Minecraft: it
asks first, the players are warned (`--now` does not wait for them) and, if you say no,
nothing changes. `ban` also asks. `--yes` does not ask, and is needed where there is no
terminal to answer in.

With Minecraft stopped the changes go into its files. Somebody whom it does not know yet needs
it started first, as only Minecraft can look for their account.

### Change the game version

```bash
mcsctl upgrade --list [--unstable]        # the versions there are; the installed one is marked
mcsctl upgrade 26.2 --check               # what it would change, nothing is changed
mcsctl upgrade 26.2                       # shows it, and asks you to type 26.2 to agree
mcsctl upgrade 26.2 --confirm 26.2        # the same without a terminal
```

The version of the game never changes without being asked, not even to a hotfix, so there is
no `--yes`: you type the version again (exactly), or give it with `--confirm`. It makes a
backup, stops Minecraft for a moment, changes the game, the loader and the mods that have a
version for it, and starts it; if it does not start, the backup is put back. The mods that
have none are disabled, and going to an older version may break the world: both are shown
first. `--now` does not wait for the players.

### Delete the server

```bash
mcsctl delete-server --confirm confirm    # or just mcsctl delete-server, and type it
```

It needs the word `confirm` (`confirmar` too), warns the players and stops Minecraft as
`stop` does (`--now` does not wait), makes a permanent `before-delete` backup, and if that cannot be
made, deletes nothing. Then it deletes the world, mods and settings of Minecraft, and
leaves an empty folder: `mcsctl` offers the setup again. It keeps the backups, the logs
(moved to `/var/lib/mcsctl/minecraft.logs-DATE`) and `config.toml`; a new `setup` writes
into that `config.toml` what you choose. It only deletes a server that mcsctl created.
If a delete is undone after the logs were moved, they stay in `minecraft.logs-DATE`.

Deleting the folder by hand (`rm -rf /var/lib/mcsctl/minecraft`) is not needed. If it is
done while Minecraft runs, the service makes the folder again once Minecraft stops, and
moves what Minecraft wrote on stopping to
`/var/lib/mcsctl/minecraft.written-after-removal-DATE`, which you can remove. If the whole
`/var/lib/mcsctl` is removed, the service cannot write in it until it starts again: it
does so by itself when Minecraft is not running, and otherwise `mcsctl status` says to
run `sudo systemctl restart mcsctl`.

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
| `--backups-every TIME` | `config.toml`'s, or `24h`: time between automatic backups; `0s` turns them off |
| `--backups-keep NUMBER` | `config.toml`'s, or `3`: temporary backups kept, 1 to 100 |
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
mcsctl backup create            # see Backups; also list, restore, keep, rename and delete
mcsctl updates                  # see Updates; also check and apply
mcsctl mods                     # see Mods; also enable, disable, remove and update
mcsctl players                  # see Players; also whitelist, op, deop, kick, ban and pardon
mcsctl delete-server            # after a permanent backup; see Delete the server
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

Forced during another operation, Minecraft stays stopped all the same: a change to mods stays
with the new ones, unchecked; after an update or a change of version its backup is put back;
and a restore finishes.

### The interface

Every screen has the tabs at the top, the content in the middle and, when it needs them,
a row of buttons at the bottom. The keys are the same everywhere; the full list is in
[docs/tui-controls.md](docs/tui-controls.md).

| Key | What it does |
|---|---|
| ↑ / ↓ | move inside the content and never reach a button; past the first or the last, they scroll the rest |
| ← / → | change the value with the focus; in the tabs, a row of buttons or a pop-up, choose |
| Space | mark a box, choose an option, or press the button with the focus |
| Enter | act: press, edit, mark a box, choose and go on |
| Tab / Shift+Tab | to the next zone / the one before; from anywhere Shift+Tab reaches the tabs |
| 1 … 6 | open a tab, unless something is being written: Summary, Console, Mods (none with Vanilla), Backups, Updates, Settings |
| Ctrl+A | in a field, select all of it: what is typed or pasted then takes its place. In the Console, the start of the line, as in a shell |
| Esc | one step back; the bar says which. It never changes the tab, quits or discards |
| PgUp / PgDn | move the focus a page; past the first or the last, or where nothing has the focus, they scroll |
| Ctrl+S, or the state at the right of the tabs | the server menu |
| Ctrl+T | free the mouse, to select text as in any terminal, and take it again |
| Ctrl+Z | suspend, as in any terminal program |
| Ctrl+C | quit (it asks first if the settings have changes not saved, or the mods changes not applied) |

The bar at the bottom names first the key for what has the focus, and last how to quit. A
pop-up takes only its own keys, Ctrl+C too, until it is answered; a click does what the
focus and Enter would. Red is for what acts on the server: stop, restart and force.
On a Mac it names the keys as a Mac keyboard has them: PgUp is Fn+↑, Home is Fn+←, End is Fn+→.

While something is being done, whoever asked for it (a start, a stop, a restart, a backup, a
restore, an update or a deletion), the row above the bar says so on every tab: what it is
doing, how far it is where that is known, and for how long, as in
`◓ Restoring · extracting 43 % · 1m 12s`. Its mark turns only while the service answers.

In Mods, each mod is a row with a box that says if it will be enabled; what is marked and not
applied is yellow. Space ticks or unticks the box, `u` marks the update found, Delete or
Backspace marks the mod to be deleted, `/` filters the list by name or file, and Enter opens
what can be done with it: check for an update, see the compatible versions, enable, disable,
update or delete it. A mod can be marked to be enabled or disabled and updated at once; deleting
takes the place of both, and Space or `u` after it takes the deletion out: the latest mark wins.
Nothing changes until Apply and restart…, which shows the whole plan first, with the backup as a
box that is marked: unticked, it warns as `--no-backup` does. After a failed start, a button
marks the mods blamed to be disabled. The marked changes live only in the panel: leaving with
some not applied asks first.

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

The Settings tab (`6`, `5` with Vanilla) and `mcsctl config` show and change the same settings: those of mcsctl, in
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
| `logs.keep_days` | Days to keep old logs | `14` | 0 to 3650; `0` keeps them all | |
| `max-players` | Max players | `20` | 1 to 1000 | restart |
| `white-list` | Invite only (whitelist) | `true` after `setup` unless `--no-whitelist`. In a server.properties without the line, the tab shows `false`, but Minecraft takes the default of its version, `true` from 26.4, and writes it at its next start | `true` or `false` | restart |
| `motd` | Server list message | `A Minecraft Server` | one line, at most 120 characters | restart |
| `difficulty` | Difficulty | `easy` | `peaceful`, `easy`, `normal`, `hard` | restart |
| `gamemode` | Game mode | `survival` | `survival`, `creative`, `adventure`, `spectator` | restart |
| `server-port` | Port | `25565` | 1024 to 65535 | restart |
| `online-mode` | Check accounts with Mojang (online-mode) | `true` | `true` or `false`: without it, anyone can join with someone else's name | restart |
| `view-distance` | View distance (chunks) | `10` | 3 to 32 | restart |
| `simulation-distance` | Simulation distance (chunks) | `10` | 3 to 32 | restart |
| `backups.every` | Backup every | `24h` | `0s` turns automatic backups off | |
| `backups.keep` | Temporary backups kept | `3` | 1 to 100 | |
| `backups.warn_players` | Warn players before a backup | `30s` | `0s` does not warn | |
| `backups.stop_server` | Stop the server for automatic backups | `false` | `true` or `false` | |
| `updates.auto_mods` | Update mods and loader by themselves | `false` | `true` or `false` | |
| `updates.check_every` | Look for updates every | `12h` | `0s` does not look by itself; otherwise at least `1h` | |
| `updates.window` | Hours for updates by themselves | `04:00-06:00` | `HH:MM-HH:MM`, local time; it may cross midnight | |
| `updates.start_timeout` | Undo an update if not started in | `30m` | `1m` to `24h`: how long Minecraft may take to start after an update or a change of version; if it takes longer, that counts as failed and the backup is put back | |
| `ui.language` | Language | `auto` | `auto`, `en`, `es` | |
| `ui.mouse` | Mouse | `true` | `true` or `false` | |

`config.toml` is read again when it changes.

Nothing is forced by itself. When the service itself stops (`systemctl stop`, shutting the
machine down), it gives Minecraft at least 5 minutes to save the world, or `stop_timeout`
if that is longer, and tells systemd to wait for it.

Minecraft keeps its logs in `/var/lib/mcsctl/minecraft/logs`. Once a day the service deletes the rotated
ones there (`*.log.gz`) older than `logs.keep_days`, and says in its log how many and how much; it never
touches `latest.log` or anything else.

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

Copyright (C) 2026 Canario0

[GNU General Public License, version 3 only](LICENSE). The package has the licenses of the
libraries that mcsctl contains, in `/usr/share/doc/mcsctl/copyright`.
