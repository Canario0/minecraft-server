# Commands

[Español](es/commands.md) · [Back to the README](../README.md)

`mcsctl` alone opens the [interface](interface.md). `mcsctl help COMMAND` explains any command.

| Command | What it does |
|---|---|
| `mcsctl setup` | [creates the server](#create-the-server) |
| `mcsctl status` | says how it is; exits with 0 if running, 3 if not, 4 if it failed |
| `mcsctl start`, `stop`, `restart` | [start and stop](#start-and-stop) it |
| `mcsctl console` | opens the interface in the Console |
| `mcsctl cmd "COMMAND"` | sends a command and shows what Minecraft says right after |
| `mcsctl logs` | [shows the log](#logs) |
| `mcsctl config` | shows and changes the [settings](settings.md) |
| `mcsctl players` | shows and changes the [players](players.md): whitelist, administrators and bans |
| `mcsctl maintenance on`, `off` | closes the server to everybody but the administrators, [for maintenance](players.md#maintenance), and opens it again |
| `mcsctl mods` | shows and changes the [mods](mods.md) |
| `mcsctl updates`, `upgrade` | [updates](mods.md#updates), and [the game version](mods.md#change-the-game-version) |
| `mcsctl backup` | makes and restores [backups](backups.md) |
| `mcsctl delete-server` | [deletes the server](#delete-the-server), after a backup |

The service does one thing at a time. What is asked for meanwhile is refused, and it says around
when it will end if it can tell.

## Create the server

`mcsctl setup` with no options asks for everything, step by step. With options it does not ask, and
needs `--accept-eula`: with it you accept the [Minecraft EULA](https://aka.ms/MinecraftEULA).

```bash
mcsctl setup --accept-eula      # Fabric, with the newest Minecraft
mcsctl setup --accept-eula --loader paper --version 26.3 --memory 4G --admin Ana
```

| Option | Default |
|---|---|
| `--loader TYPE` | `fabric`, for mods. Also `paper`, for plugins (only builds marked `STABLE`), and `vanilla`, the plain game. It cannot change once the world exists |
| `--version V` | the newest stable Minecraft that the type has |
| `--memory SIZE` | Java's heap, like `512M` or `6G`: what the machine or its container has minus 2 GB, and at least 1 GB |
| `--mods NAMES` | none: mods or plugins of Modrinth to install before the first start, like `lithium,ferrite-core` |
| `--admin PLAYER` | nobody: the player who will be an administrator (op) |
| `--no-whitelist` | with a whitelist: only who is on it can join. Without it, anybody with the address can |
| `--hardcore` | off: whoever dies can only watch. It is set when the world is created |
| `--unstable` | off: also snapshots, pre-releases, release candidates and Paper's beta builds |
| `--backups-every TIME` | what `config.toml` has, or `24h`; `0s` turns automatic backups off |
| `--backups-keep NUMBER` | what `config.toml` has, or `3`: temporary backups kept, 1 to 100 |
| `--recover` | off: keeps the server that is there, whose mcsctl settings are missing, and only writes them. It takes only `--memory`, and does not need `--accept-eula` |

`/var/lib/mcsctl/minecraft` has to be empty, except with `--recover`.

## Start and stop

`stop` saves the world first. If somebody is playing, they are told in the game and have 10 seconds
(`server.warn_players`), and Ctrl+C cancels during that countdown. After it, Ctrl+C only leaves and
the stop goes on. `restart` does the same. With `--now` the players are told, but nobody waits.

After a `stop`, Minecraft stays stopped until somebody starts it or the machine boots again.

> [!WARNING]
> `mcsctl stop --force` ends Minecraft at once **without saving the world**: what happened since the
> last save is lost. Try a normal `stop` first. It asks before doing it, unless you add `--yes`.

It also works during another operation, and Minecraft stays stopped. If the operation has not begun to
change files, it is cancelled and nothing changes. If it has, a change to mods keeps the new ones,
without checking that Minecraft starts with them; an update or a change of version puts its backup
back; a restore finishes.

A forced stop says at the end whether Minecraft was forced, had already stopped, or that it is not
known yet; then see `mcsctl status`.

When the service itself stops, as when the machine shuts down, it gives Minecraft at least 5
minutes to save the world, or `server.stop_timeout` if that is longer. Nothing is forced by itself.

## Logs

```bash
mcsctl logs                              # the last 50 lines
mcsctl logs -n 200 -f                    # the last 200, then new ones until Ctrl+C
mcsctl logs --level warn --grep joined   # only some lines
```

Minecraft keeps them in `/var/lib/mcsctl/minecraft/logs`. Once a day the service deletes the old
ones (`*.log.gz`) after `logs.keep_days`, and never touches `latest.log`.

## Delete the server

```bash
mcsctl delete-server                      # asks you to type the word confirm
mcsctl delete-server --confirm confirm    # the same without a terminal
```

It warns the players, stops Minecraft and makes a permanent backup; if that cannot be made, nothing
is deleted. Then it deletes the world, the mods and the settings of Minecraft, and `mcsctl` offers
the setup again. It only deletes a server that mcsctl created.

It keeps the backups, `config.toml` (a new `setup` writes what you choose in it) and the logs, which
go to `/var/lib/mcsctl/minecraft.logs-DATE`. They stay there even if the delete is undone.

<details>
<summary>If you delete the folders by hand</summary>

There is no need to. If `/var/lib/mcsctl/minecraft` is removed while Minecraft runs, the service
makes it again once Minecraft stops. What Minecraft wrote on stopping goes to
`/var/lib/mcsctl/minecraft.written-after-removal-DATE`, which you can remove.

If the whole `/var/lib/mcsctl` is removed, the service has to start again before it can write there.
It does so by itself when Minecraft is not running; otherwise `mcsctl status` says to run
`sudo systemctl restart mcsctl`.

</details>
