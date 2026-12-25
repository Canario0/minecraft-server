# Settings

[Español](es/settings.md) · [Back to the README](../README.md)

Change them in the Settings tab, or with:

```bash
mcsctl config get                  # all of them, with their keys
mcsctl config set max-players 10
mcsctl config edit                 # config.toml in your editor
mcsctl config edit --properties    # server.properties
```

`config set` and `config edit` save at once; in the tab, a change waits for **Save**. Those marked ↻
apply when Minecraft starts again (`mcsctl restart`); until then the tab and `config get` say so.
What is changed outside mcsctl, in the game or by hand, is kept too.

## Server

| Key | In the tab | Default | Values |
|---|---|---|---|
| `server.memory` ↻ | Memory | what the machine or its container has minus 2 GB, at least 1 GB | like `512M` or `6G`, at most what the machine has |
| `server.stop_timeout` | Time to stop before offering to force | `1m` | at most `1h` |
| `server.warn_players` | Warn players before a stop | `10s` | `0s` does not warn |
| `logs.keep_days` | Days to keep old logs | `14` | 0 to 3650; `0` keeps them all |

## Backups

| Key | In the tab | Default | Values |
|---|---|---|---|
| `backups.every` | Backup every | `24h` | `0s` turns automatic backups off |
| `backups.keep` | Temporary backups kept | `3` | 1 to 100 |
| `backups.warn_players` | Warn players before a backup | `30s` | `0s` does not warn |
| `backups.stop_server` | Stop the server for automatic backups | `false` | `true` or `false` |
| `backups.dir` | not there | `/var/lib/mcsctl/backups` | see [Use another folder](backups.md#use-another-folder) |

## Updates

| Key | In the tab | Default | Values |
|---|---|---|---|
| `updates.auto_mods` | Update mods and loader by themselves | `false` | `true` or `false` |
| `updates.check_every` | Look for updates every | `12h` | at least `1h`; `0s` does not look by itself |
| `updates.window` | Hours for updates by themselves | `04:00-06:00` | `HH:MM-HH:MM`, local time; it may cross midnight |
| `updates.start_timeout` | Undo an update if not started in | `30m` | `1m` to `24h` |

If an old `config.toml` has less than `1h` in `updates.check_every`, `1h` is used and `mcsctl status`
says so.

## Minecraft

| Key | In the tab | Default | Values |
|---|---|---|---|
| `max-players` ↻ | Max players | `20` | 1 to 1000 |
| `white-list` ↻ | Invite only (whitelist) | `true` after `setup`, unless `--no-whitelist` | `true` or `false` |
| `motd` ↻ | Server list message | `A Minecraft Server` | one line, at most 120 characters |
| `difficulty` ↻ | Difficulty | `easy` | `peaceful`, `easy`, `normal`, `hard` |
| `gamemode` ↻ | Game mode | `survival` | `survival`, `creative`, `adventure`, `spectator` |
| `server-port` ↻ | Port | `25565` | 1024 to 65535 |
| `online-mode` ↻ | Check accounts with Mojang (online-mode) | `true` | `true` or `false` |
| `view-distance` ↻ | View distance (chunks) | `10` | 3 to 32 |
| `simulation-distance` ↻ | Simulation distance (chunks) | `10` | 3 to 32 |

> [!WARNING]
> Without `online-mode`, anyone can join with someone else's name.

Turning `white-list` on also puts the administrators in the [whitelist](players.md#the-whitelist).

If `server.properties` has no `white-list` line, the tab shows `false`, but Minecraft takes the default
of its version (`true` from 26.4) and writes it at its next start.

## Interface

| Key | In the tab | Default | Values |
|---|---|---|---|
| `ui.language` | Language | `auto` | `auto`, `en`, `es` |
| `ui.mouse` | Mouse | `true` | `true` or `false` |
